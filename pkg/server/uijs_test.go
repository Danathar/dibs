package server

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// uiJSFunc returns the source of the top-level `function <name>(` block in the
// inline script of the served index.html, for execution under node.
func uiJSFunc(t *testing.T, html, name string) string {
	t.Helper()
	start := strings.Index(html, "function "+name+"(")
	if start < 0 {
		t.Fatalf("function %s not found in UI page", name)
	}
	open := strings.Index(html[start:], "{")
	if open < 0 {
		t.Fatalf("function %s has no body", name)
	}
	depth := 0
	for i := start + open; i < len(html); i++ {
		switch html[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return html[start : i+1]
			}
		}
	}
	t.Fatalf("function %s has unbalanced braces", name)
	return ""
}

// runUIJS executes script with node and returns stdout. It skips the test when
// node is not on PATH.
func runUIJS(t *testing.T, script string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	f := filepath.Join(t.TempDir(), "ui.js")
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, f).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return string(out)
}

func TestUIParseResponseBehaviour(t *testing.T) {
	h := newTestServer(t, "/")
	rec := doJSON(t, h, "GET", "/", "", nil)
	fn := uiJSFunc(t, rec.Body.String(), "parseResponse")

	cases := []struct {
		name   string
		status int
		body   string
		wantOK bool
		want   string
	}{
		{"html 502", 502, "<html><body>Bad Gateway</body></html>", false, "HTTP 502"},
		{"json error", 400, `{"error":"nope"}`, false, "nope"},
		{"plain text 405", 405, "405 method not allowed", false, "HTTP 405"},
		{"empty error body", 500, "", false, "HTTP 500"},
		{"json ok", 200, `{"ok":true}`, true, `{"ok":true}`},
		{"empty 2xx", 200, "", false, "HTTP 200: unexpected non-JSON response"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bodyJSON, _ := json.Marshal(tc.body)
			script := fn + `
var r = {ok: ` + map[bool]string{true: "true", false: "false"}[tc.status < 400] + `, status: ` + itoa(tc.status) + `, text: function () { return Promise.resolve(` + string(bodyJSON) + `); }};
parseResponse(r).then(
  function (v) { console.log(JSON.stringify({ok: true, v: JSON.stringify(v)})); },
  function (e) { console.log(JSON.stringify({ok: false, v: e.message, status: e.status})); });
`
			var got struct {
				OK     bool   `json:"ok"`
				V      string `json:"v"`
				Status int    `json:"status"`
			}
			out := runUIJS(t, script)
			if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &got); err != nil {
				t.Fatalf("bad node output %q: %v", out, err)
			}
			// The recorder tells a 429 from other failures by this status.
			if tc.status >= 400 && got.Status != tc.status {
				t.Errorf("error status = %d, want %d", got.Status, tc.status)
			}
			if got.OK != tc.wantOK || got.V != tc.want {
				t.Errorf("got ok=%v %q, want ok=%v %q", got.OK, got.V, tc.wantOK, tc.want)
			}
		})
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestUIAudioFileInfoMatchesRecorderMime(t *testing.T) {
	h := newTestServer(t, "/")
	rec := doJSON(t, h, "GET", "/", "", nil)
	fn := uiJSFunc(t, rec.Body.String(), "audioFileInfo")
	script := fn + `
var cases = ['audio/webm;codecs=opus', 'audio/webm', 'audio/ogg;codecs=opus', 'audio/mp4', 'AUDIO/MP4;codecs=mp4a.40.2', 'video/mp4', ''];
console.log(JSON.stringify(cases.map(audioFileInfo)));
`
	var got []struct{ Ext, Type string }
	if err := json.Unmarshal([]byte(strings.TrimSpace(runUIJS(t, script))), &got); err != nil {
		t.Fatal(err)
	}
	want := [][2]string{{"webm", "audio/webm"}, {"webm", "audio/webm"}, {"ogg", "audio/ogg"}, {"m4a", "audio/mp4"}, {"m4a", "audio/mp4"}, {"mp4", "video/mp4"}, {"webm", "audio/webm"}}
	for i, w := range want {
		if got[i].Ext != w[0] || got[i].Type != w[1] {
			t.Errorf("case %d = %+v, want %v", i, got[i], w)
		}
	}
}

func TestUIRecordLevelIsRMSAndLightsSegments(t *testing.T) {
	h := newTestServer(t, "/")
	rec := doJSON(t, h, "GET", "/", "", nil)
	body := rec.Body.String()
	for _, want := range []string{`id="intake-level"`, `id="intake-level-num"`, "createAnalyser", "requestAnimationFrame(tick)", "cancelAnimationFrame(recordMeterFrame)"} {
		if !strings.Contains(body, want) {
			t.Errorf("UI page missing %q", want)
		}
	}
	script := `var RECORD_LEVEL_BYTE_MID = 128, RECORD_LEVEL_GAIN = 3, RECORD_LEVEL_SEGMENTS = 5;
` + uiJSFunc(t, body, "recordLevel") + "\n" + uiJSFunc(t, body, "recordLevelSegments") + `
var silent = new Uint8Array(64).fill(128);
var square = new Uint8Array(64); for (var i = 0; i < 64; i++) square[i] = i % 2 ? 128 + 13 : 128 - 13;
var loud = new Uint8Array(64); for (var j = 0; j < 64; j++) loud[j] = j % 2 ? 255 : 0;
console.log(JSON.stringify([recordLevel(silent), Math.round(recordLevel(square) * 100), recordLevel(loud), recordLevel(null),
  recordLevelSegments(0), recordLevelSegments(0.5), recordLevelSegments(1), recordLevelSegments(2), recordLevelSegments(NaN)]));
`
	var got []float64
	if err := json.Unmarshal([]byte(strings.TrimSpace(runUIJS(t, script))), &got); err != nil {
		t.Fatal(err)
	}
	// square wave of amplitude 13/128 has RMS 0.1016, times gain 3 = 0.30.
	want := []float64{0, 30, 1, 0, 0, 3, 5, 5, 0}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("case %d = %v, want %v (all %v)", i, got[i], w, got)
		}
	}
}

// A recording the server refuses or fails to transcribe is offered for saving;
// one it transcribes is not.
func TestUIFailedRecordingCanBeSaved(t *testing.T) {
	h := newTestServer(t, "/")
	page := doJSON(t, h, "GET", "/", "", nil).Body.String()
	// .pill sets display, which beats the hidden attribute without its own rule.
	for _, want := range []string{`id="intake-save" hidden`, "#intake-save[hidden] { display: none; }"} {
		if !strings.Contains(page, want) {
			t.Fatalf("UI page missing %q", want)
		}
	}
	fns := uiJSFunc(t, page, "audioFileInfo") + "\n" + uiJSFunc(t, page, "offerRecording") + "\n" + uiJSFunc(t, page, "finishRecording")
	cases := []struct {
		name         string
		uploadFailed bool
		refused      bool
		blobs        string
		wantSaved    string
		wantStatus   string
	}{
		{"fallback refused", true, true, "['ab', 'cd']", "abcd", "limit reached Save the recording, then use Attach file to try again."},
		{"finish fails", false, true, "['ab', 'cd']", "abcd", "limit reached Save the recording, then use Attach file to try again."},
		{"nothing recorded", true, true, "[]", "", "limit reached"},
		{"fallback accepted", true, false, "['ab', 'cd']", "", "added"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			script := fns + `
var els = {}, saved = null;
function $(id) { return els[id] = els[id] || { hidden: true, href: '' }; }
URL.createObjectURL = function (b) { saved = b; return 'blob:x'; };
function setIntakeStatus(m) { $('status').text = m; }
function appendIntakeText() { setIntakeStatus('added'); }
function answer() { return ` + map[bool]string{true: "Promise.reject(new Error('limit reached'))", false: "Promise.resolve({text: 'hi'})"}[tc.refused] + `; }
var api = answer, apiForm = answer, fetch = function () { return Promise.resolve(); };
var recordMime = 'audio/ogg;codecs=opus', recordSession = 's', recordBlobs = ` + tc.blobs + `;
var recordUploadFailed = ` + map[bool]string{true: "true", false: "false"}[tc.uploadFailed] + `, recordUploadChain = Promise.resolve();
finishRecording();
setTimeout(async function () {
  var a = $('intake-save');
  console.log(JSON.stringify({saved: saved ? await saved.text() : '', shown: !a.hidden, name: a.download || '', status: $('status').text, kept: recordBlobs.length}));
}, 20);
`
			var got struct {
				Saved, Name, Status string
				Shown               bool
				Kept                int
			}
			out := runUIJS(t, script)
			if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &got); err != nil {
				t.Fatalf("bad node output %q: %v", out, err)
			}
			wantName := ""
			if tc.wantSaved != "" {
				wantName = "idea.ogg"
			}
			if got.Saved != tc.wantSaved || got.Shown != (tc.wantSaved != "") || got.Name != wantName || got.Status != tc.wantStatus || got.Kept != 0 {
				t.Errorf("got %+v, want saved %q as %q with status %q", got, tc.wantSaved, wantName, tc.wantStatus)
			}
		})
	}
}

// TestUIWizardModerationGate pins the submission wizard's step ③ behavior
// under moderation states: a suppressed idea (pending, flagged, rejected)
// must not fetch matches, promise offer actions, or show the external-offer
// panel — all of those 400 until an admin approves — while an approved (or
// legacy state-less) idea keeps the immediate match flow.
func TestUIWizardModerationGate(t *testing.T) {
	h := newTestServer(t, "/")
	rec := doJSON(t, h, "GET", "/", "", nil)
	body := rec.Body.String()

	run := func(ideaJSON string) map[string]any {
		t.Helper()
		script := `
var calls = [];
var els = {};
function fakeEl(id) {
  if (!els[id]) els[id] = {id: id, innerHTML: '', textContent: '', hidden: false, kids: [],
    appendChild: function (c) { this.kids.push(c); return c; }};
  return els[id];
}
var $ = fakeEl;
var document = {createElement: function (tag) { return {tag: tag, textContent: '', className: ''}; }};
function setWizStep(n) { calls.push('step' + n); }
function symChip(s) { return '$' + s + ' '; }
function esc(s) { return String(s).replace(/&/g, '&amp;'); }
function showErr(m) { calls.push('err:' + m); }
var listingTargetRepo = null;
function renderWizMatches() { calls.push('renderWizMatches'); }
var moderationLabels = { pending: 'awaiting review', flagged: 'flagged', rejected: 'rejected' };
var IDEA = ` + ideaJSON + `;
function saveIdea() { return Promise.resolve(IDEA); }
function api(method, path) { calls.push(method + ' ' + path); return Promise.resolve({matches: [], cncf: []}); }
` + uiJSFunc(t, body, "moderationReason") + "\n" +
			uiJSFunc(t, body, "renderWizPending") + "\n" +
			uiJSFunc(t, body, "goWizMatch") + `
goWizMatch();
setTimeout(function () {
  console.log(JSON.stringify({
    calls: calls,
    extHidden: els['wiz-external'] ? els['wiz-external'].hidden : 'missing',
    note: els['wiz-saved-note'] ? els['wiz-saved-note'].innerHTML : 'missing',
    matches: (els['wiz-matches'].kids || []).map(function (k) { return k.textContent; })
  }));
}, 0);
`
		var got map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(runUIJS(t, script))), &got); err != nil {
			t.Fatalf("bad node output: %v", err)
		}
		return got
	}

	cases := []struct {
		name      string
		ideaJSON  string
		wantCalls []string // exact call log
		wantExt   bool     // external-offer panel hidden?
		noteHas   string   // substring required in the saved note
		matchHas  string   // substring required in the matches area text
	}{
		{
			name:      "pending idea skips matching and offers",
			ideaJSON:  `{"id":"i1","symbol":"ABC","title":"Tabs & spaces","moderationState":"pending"}`,
			wantCalls: []string{"step3"},
			wantExt:   true,
			noteHas:   "awaiting review",
			matchHas:  "Awaiting admin review",
		},
		{
			name:      "approved idea keeps the immediate match flow",
			ideaJSON:  `{"id":"i2","symbol":"XYZ","title":"Fine","moderationState":"approved"}`,
			wantCalls: []string{"step3", "GET ideas/i2/matches", "renderWizMatches"},
			wantExt:   false,
			noteHas:   "Offer it to a hive repo",
			matchHas:  "",
		},
		{
			name:      "legacy state-less idea treated as approved",
			ideaJSON:  `{"id":"i4","symbol":"OLD","title":"Legacy"}`,
			wantCalls: []string{"step3", "GET ideas/i4/matches", "renderWizMatches"},
			wantExt:   false,
			noteHas:   "Offer it to a hive repo",
			matchHas:  "",
		},
		{
			name: "rejected idea shows the reason and the revise path",
			ideaJSON: `{"id":"i3","symbol":"REJ","title":"Spammy","moderationState":"rejected",` +
				`"reviews":[{"to":"rejected","reason":"promo links"}]}`,
			wantCalls: []string{"step3"},
			wantExt:   true,
			noteHas:   "rejected",
			matchHas:  "promo links",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := run(tc.ideaJSON)
			var calls []string
			for _, c := range got["calls"].([]any) {
				calls = append(calls, c.(string))
			}
			if !slices.Equal(calls, tc.wantCalls) {
				t.Errorf("calls = %v, want %v", calls, tc.wantCalls)
			}
			if ext, _ := got["extHidden"].(bool); ext != tc.wantExt {
				t.Errorf("wiz-external hidden = %v, want %v", ext, tc.wantExt)
			}
			note, _ := got["note"].(string)
			if !strings.Contains(note, tc.noteHas) {
				t.Errorf("saved note %q missing %q", note, tc.noteHas)
			}
			var matchText string
			if ms, ok := got["matches"].([]any); ok {
				for _, m := range ms {
					matchText += m.(string)
				}
			}
			if tc.matchHas != "" && !strings.Contains(matchText, tc.matchHas) {
				t.Errorf("matches text %q missing %q", matchText, tc.matchHas)
			}
		})
	}
}
