package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/dibs/pkg/store"
)

// Read exact wire keys from docs/credit-wall-api.md. Using the server's
// response structs here would let a renamed JSON tag change both sides of
// the test. Ignore additional keys so compatible extensions still pass.
type publicObject map[string]json.RawMessage

func publicField[T any](t *testing.T, obj publicObject, key string) T {
	t.Helper()
	raw, ok := obj[key]
	if !ok {
		t.Fatalf("missing required field %q", key)
	}
	var value *T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("invalid %q: %v", key, err)
	}
	if value == nil {
		t.Fatalf("unexpected null at %q", key)
	}
	return *value
}

func publicRows(t *testing.T, h http.Handler, path, key string) []publicObject {
	t.Helper()
	rec := doJSON(t, h, http.MethodGet, path, "", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("GET %s: %d %q: %s", path, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	for _, secret := range []string{"private body", "Secret draft"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("GET %s exposed %q: %s", path, secret, rec.Body)
		}
	}
	return publicField[[]publicObject](t, decode[publicObject](t, rec), key)
}

func TestPublicReadContractEmpty(t *testing.T) {
	h := newTestServer(t, "")
	for _, key := range []string{"credits", "leaderboard"} {
		if rows := publicRows(t, h, "/api/"+key, key); len(rows) != 0 {
			t.Errorf("expected empty %s array, got %v", key, rows)
		}
	}
}

func TestCreditWallContract(t *testing.T) {
	h, st := newTestServerWithStore(t, "/dibs")
	legacy := &store.Idea{
		Author: "alice", AuthorDisplay: "Alice A", Title: "Export", Body: "private body",
		Visibility: store.VisibilityPublic, Status: store.StatusSettled, ModerationState: store.ModerationApproved,
		TargetRepo: "org/one", IssueURL: "https://github.com/org/one/issues/1",
	}
	if err := st.Create(legacy); err != nil {
		t.Fatal(err)
	}
	// The newer update sorts first even though its settlement predates the
	// legacy row's fallback timestamp.
	private := &store.Idea{
		Author: "bob", AuthorDisplay: "Bob B", Title: "Import", Body: "private body", TLDR: "Import data",
		Visibility: store.VisibilityPrivate, Status: store.StatusSettled, ModerationState: store.ModerationApproved,
		TargetRepo: "org/two", IssueURL: "https://github.com/org/two/issues/2",
		SettledAt: legacy.UpdatedAt.Add(-time.Hour),
	}
	for _, idea := range []*store.Idea{
		private,
		{Author: "alice", Title: "Accepted", Body: "private body", Visibility: store.VisibilityPublic,
			Status: store.StatusAccepted, ModerationState: store.ModerationApproved},
		{Author: "bob", Title: "Flagged", Body: "private body", Visibility: store.VisibilityPublic,
			Status: store.StatusSettled, ModerationState: store.ModerationFlagged},
	} {
		if err := st.Create(idea); err != nil {
			t.Fatal(err)
		}
	}

	rows := publicRows(t, h, "/dibs/api/credits", "credits")
	if len(rows) != 2 {
		t.Fatalf("expected only approved settlements, got %v", rows)
	}
	for i, idea := range []*store.Idea{private, legacy} {
		row := rows[i]
		for key, want := range map[string]string{
			"author": idea.Author, "authorDisplay": idea.AuthorDisplay, "title": idea.Title,
			"repoID": idea.TargetRepo, "issueURL": idea.IssueURL,
		} {
			if got := publicField[string](t, row, key); got != want {
				t.Errorf("credits[%d].%s = %q, want %q", i, key, got, want)
			}
		}
		for _, key := range []string{"symbol", "tldr"} {
			if _, present := row[key]; present {
				publicField[string](t, row, key)
			}
		}
		for _, key := range []string{"id", "body", "offers"} {
			if _, present := row[key]; present {
				t.Errorf("credits[%d] exposed %q", i, key)
			}
		}
	}
	if got := publicField[time.Time](t, rows[0], "settledAt"); !got.Equal(private.SettledAt) {
		t.Errorf("settledAt = %v, want %v", got, private.SettledAt)
	}
	if got := publicField[time.Time](t, rows[1], "settledAt"); !got.Equal(legacy.UpdatedAt) {
		t.Errorf("legacy settledAt = %v, want %v", got, legacy.UpdatedAt)
	}
}

func TestLeaderboardContract(t *testing.T) {
	h, st := newTestServerWithStore(t, "/dibs")
	// Charlie's private draft raises his score. Bob's flagged settlement
	// contributes nothing, leaving him tied with Alice. Only approved
	// settlements qualify an author for a row.
	for _, idea := range []*store.Idea{
		{Author: "bob", Title: "Bob's idea", Status: store.StatusSettled, ModerationState: store.ModerationApproved},
		{Author: "alice", Title: "Alice's idea", Status: store.StatusSettled, ModerationState: store.ModerationApproved},
		{Author: "charlie", Title: "Charlie's idea", Status: store.StatusSettled, ModerationState: store.ModerationApproved},
		{Author: "charlie", Title: "Secret draft", Status: store.StatusDraft, ModerationState: store.ModerationApproved},
		{Author: "bob", Title: "Flagged", Status: store.StatusSettled, ModerationState: store.ModerationFlagged},
		{Author: "dan", Title: "Rejected", Status: store.StatusSettled, ModerationState: store.ModerationRejected},
		{Author: "eve", Title: "Unsettled", Status: store.StatusAccepted, ModerationState: store.ModerationApproved},
	} {
		idea.AuthorDisplay = "Display " + idea.Author
		idea.Body = "private body"
		idea.Visibility = store.VisibilityPrivate
		if err := st.Create(idea); err != nil {
			t.Fatal(err)
		}
	}

	rows := publicRows(t, h, "/dibs/api/leaderboard", "leaderboard")
	if len(rows) != 3 {
		t.Fatalf("expected three eligible authors, got %v", rows)
	}
	for i, author := range []string{"charlie", "alice", "bob"} {
		row := rows[i]
		if publicField[int](t, row, "rank") != i+1 || publicField[string](t, row, "author") != author ||
			publicField[int](t, row, "settled") != 1 {
			t.Errorf("leaderboard[%d] = %v, want rank %d, author %q, one settlement", i, row, i+1, author)
		}
		if got := publicField[string](t, row, "authorDisplay"); got != "Display "+author {
			t.Errorf("leaderboard[%d].authorDisplay = %q, want display name for %s", i, got, author)
		}
		level := publicField[publicObject](t, row, "level")
		publicField[string](t, level, "name")
		publicField[string](t, level, "emoji")
		publicField[int](t, level, "min")
		badges := publicField[[]publicObject](t, row, "badges")
		if len(badges) == 0 {
			t.Fatal("fixture needs an earned badge to exercise the badge schema")
		}
		for _, badge := range badges {
			for _, key := range []string{"id", "name", "emoji", "desc"} {
				publicField[string](t, badge, key)
			}
		}
		for _, key := range []string{"title", "body", "nextLevel", "toNext", "pct"} {
			if _, present := row[key]; present {
				t.Errorf("leaderboard[%d] exposed %q", i, key)
			}
		}
	}
	charlie := publicField[int](t, rows[0], "score")
	alice := publicField[int](t, rows[1], "score")
	bob := publicField[int](t, rows[2], "score")
	if charlie <= alice || alice != bob {
		t.Errorf("expected Charlie ahead of tied Alice and Bob, got scores %d, %d, %d", charlie, alice, bob)
	}
}
