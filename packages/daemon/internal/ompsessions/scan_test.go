package ompsessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const describedSession = `{"type":"title","v":1,"title":"Legion tester · INFRA-204","source":"auto","updatedAt":"2026-10-26T00:00:00.000Z","pad":"   "}
{"type":"session","version":3,"id":"0001","timestamp":"2026-10-26T00:00:00.000Z","cwd":"/work","title":"older title","parentSession":"/sessions/parent.jsonl"}
not json
{"type":"custom","customType":"envoy-role-claim","data":{"role":"legion-infra-infra-204-tester","session_id":"0001","client_instance_id":"instance-1"},"id":"a2","parentId":null}
`

func TestDescribeReadsTitleHeaderAndRoleClaim(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
