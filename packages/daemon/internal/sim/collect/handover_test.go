package collect

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

func TestCollectedNativeHandoverKeepsItsFormerTree(t *testing.T) {
	t.Parallel()
	line, err := raw.ParseLogLine([]byte(`{"time":"2001-03-05T10:00:00Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if line == nil {
		t.Fatal("collection would discard the native handover line")
	}
	if got := issuesOfLine(line); !reflect.DeepEqual(got, []string{"ACME-1", "ACME-9"}) {
		t.Errorf("handover issues = %v; want its issue and former tree", got)
	}
}
