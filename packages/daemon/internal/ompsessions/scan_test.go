package ompsessions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const describedSession = `{"type":"title","v":1,"title":"Legion tester · INFRA-204","source":"auto","updatedAt":"2026-10-26T00:00:00.000Z","pad":"   "}
{"type":"session","version":3,"id":"0001","timestamp":"2026-10-26T00:00:00.000Z","cwd":"/work","title":"older title","parentSession":"/sessions/parent.jsonl"}
not json
{"type":"custom","customType":"envoy-role-claim","data":{"role":"legion-infra-infra-204-tester","session_id":"0001","client_instance_id":"instance-1"},"id":"a2","parentId":null}
`

// A session describes itself by its title slot (over its header's title), its header, and the role
// its last envoy-role-claim entry names. A hand-back clears the role. A head-only read omits it.
func TestDescribeReadsTitleHeaderAndRoleClaim(t *testing.T) {
	d := Describe([]byte(describedSession))
	want := Description{
		Title: "Legion tester · INFRA-204", TitleSource: "auto", ID: "0001", Timestamp: "2026-10-26T00:00:00.000Z", Cwd: "/work",
		ParentSession: "/sessions/parent.jsonl", RoleClaim: "legion-infra-infra-204-tester",
	}
	if d != want {
		t.Errorf("Describe = %+v, want %+v", d, want)
	}
	released := Describe([]byte(describedSession + `{"type":"custom","customType":"envoy-role-claim","data":{"role":null},"id":"a3","parentId":"a2"}` + "\n"))
	if released.RoleClaim != "" {
		t.Errorf("after a hand-back the role claim = %q, want none", released.RoleClaim)
	}
	// Only an envoy-role-claim entry names the role: another custom entry whose text holds that
	// name does not clear it.
	other := Describe([]byte(describedSession + `{"type":"custom","customType":"note","data":{"text":"envoy-role-claim","role":null},"id":"a3","parentId":"a2"}` + "\n"))
	if other.RoleClaim != want.RoleClaim {
		t.Errorf("after another custom entry the role claim = %q, want %q", other.RoleClaim, want.RoleClaim)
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
	want.RoleClaim = ""
	head, err := DescribeFile(path, false)
	if err != nil || head != want {
		t.Errorf("DescribeFile head only = %+v, %v; want %+v", head, err, want)
	}
}

func TestDescribeFileLimitsTheHeadRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	content := strings.Repeat("x", headBytes+1) + "\n" + `{"type":"session","id":"0001"}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := DescribeFile(path, false); err != nil || got != (Description{}) {
		t.Errorf("DescribeFile head only = %+v, %v; want no description", got, err)
	}
	if got, err := DescribeFile(path, true); err != nil || got.ID != "0001" {
		t.Errorf("DescribeFile with claims = %+v, %v; want id 0001", got, err)
	}
}

func TestProbeReadsTheSessionTablesWithoutRequiringThem(t *testing.T) {
	t.Parallel()
	conn := connect(t)
	ctx := t.Context()
	if err := Probe(ctx, conn); err != nil {
		t.Fatalf("probe without session tables: %v", err)
	}
	if _, err := Import(ctx, conn, "/s/a.jsonl", []byte(describedSession), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := Probe(ctx, conn); err != nil {
		t.Fatalf("probe with session tables: %v", err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := Probe(ctx, conn); err == nil {
		t.Fatal("probe accepted a closed connection")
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

func TestTitlesLimitsTheHeadToBytesAcrossParts(t *testing.T) {
	conn := connect(t)
	ctx := context.Background()
	const path = "/s/long-head.jsonl"
	// The row ends one byte before the limit. The part starts with the newline of the
	// first line, so there is no room left for the header.
	prefix := strings.Repeat("é", headBytes/2-1) + "x"
	part := "\n" + `{"type":"session","id":"0001"}` + "\n"
	now := time.Now()
	if _, err := Import(ctx, conn, path, []byte(prefix), now); err != nil {
		t.Fatal(err)
	}
	if err := Append(ctx, conn, path, int64(len(prefix)), []byte(part), now); err != nil {
		t.Fatal(err)
	}
	titled, err := Titles(ctx, conn)
	want := Titled{Path: path}
	if err != nil || len(titled) != 1 || titled[0] != want {
		t.Errorf("Titles = %+v, %v; want [%+v]", titled, err, want)
	}
}
