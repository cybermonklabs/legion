package ompsessions

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const describedSession = `{"type":"title","v":1,"title":"Legion tester · INFRA-204","source":"auto","updatedAt":"2026-10-26T00:00:00.000Z","pad":"   "}
{"type":"session","version":3,"id":"0001","timestamp":"2026-10-26T00:00:00.000Z","cwd":"/work","title":"older title","parentSession":"/sessions/parent.jsonl"}
{"type":"custom","customType":"legion-managed-session","data":{"session_id":"0001"},"id":"a1","parentId":null}
not json
{"type":"custom","customType":"envoy-role-claim","data":{"role":"legion-infra-infra-204-tester"},"id":"a2","parentId":"a1"}
`

// A session describes itself by its title slot (over its header's title), its header, and the role
// its last envoy-role-claim entry names; a hand-back clears the role. A file read for its head only
// stops at the header.
func TestDescribeReadsTitleHeaderAndRoleClaim(t *testing.T) {
	d := Describe([]byte(describedSession))
	want := Description{
		Title: "Legion tester · INFRA-204", TitleSource: "auto", ID: "0001", Timestamp: "2026-10-26T00:00:00.000Z", Cwd: "/work",
		ParentSession: "/sessions/parent.jsonl", RoleClaim: "legion-infra-infra-204-tester", ManagedSession: "0001",
	}
	if d != want {
		t.Errorf("Describe = %+v, want %+v", d, want)
	}
	released := Describe([]byte(describedSession + `{"type":"custom","customType":"envoy-role-claim","data":{"role":null},"id":"a3","parentId":"a2"}` + "\n"))
	if released.RoleClaim != "" {
		t.Errorf("after a hand-back the role claim = %q, want none", released.RoleClaim)
	}
	if noSlot := Describe([]byte(describedSession[len(`{"type":"title","v":1,"title":"Legion tester · INFRA-204","source":"auto","updatedAt":"2026-10-26T00:00:00.000Z","pad":"   "}`)+1:])); noSlot.Title != "older title" {
		t.Errorf("with no title slot the title = %q, want the header's", noSlot.Title)
	}

	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(describedSession), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := DescribeFile(path, true); err != nil || got != want {
		t.Errorf("DescribeFile = %+v, %v; want %+v", got, err, want)
	}
	head, err := DescribeFile(path, false)
	if err != nil || head.Title != want.Title || head.ID != "0001" || head.RoleClaim != "" || head.ManagedSession != "" {
		t.Errorf("DescribeFile head only = %+v, %v; want the title and header alone", head, err)
	}
}

// The table's sessions list with the title column where Oh My Pi set one, and otherwise the title
// slot of the content Import copied.
func TestTitlesListsTheColumnOrTheContentsTitle(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	if titled, err := Titles(ctx, conn); err != nil || len(titled) != 0 {
		t.Fatalf("Titles before any table = %v, %v; want none", titled, err)
	}
	if _, err := Import(ctx, conn, "/s/a.jsonl", []byte(describedSession), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(ctx, conn, "/s/b.jsonl", []byte(describedSession), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.c.Exec(ctx, "UPDATE omp_session_files SET title = 'Renamed', title_source = 'user' WHERE path = '/s/b.jsonl'"); err != nil {
		t.Fatal(err)
	}
	titled, err := Titles(ctx, conn)
	if err != nil || len(titled) != 2 {
		t.Fatalf("Titles = %v, %v", titled, err)
	}
	if titled[0].Path != "/s/a.jsonl" || titled[0].Title != "Legion tester · INFRA-204" || titled[0].TitleSource != "auto" || titled[0].ParentSession != "/sessions/parent.jsonl" {
		t.Errorf("the imported row = %+v, want the content's title and header", titled[0])
	}
	if titled[1].Title != "Renamed" || titled[1].TitleSource != "user" || titled[1].ID != "0001" {
		t.Errorf("the titled row = %+v, want the column's title", titled[1])
	}
}
