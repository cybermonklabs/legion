package projectrepos_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread/dispatchreadtest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/projectrepos"
)

func TestTheBrokerReadsAProjectsRepositoriesAsDispatchAnswersThem(t *testing.T) {
	t.Parallel()
	client := projectrepos.New(dispatchreadtest.Recorded(t, "dispatch-answers.json"), projectaccesstest.StaticAccount("fixture-access-token"), nil)
	for project, want := range map[string][]string{"PRIV": {"acme/gadgets", "acme/widgets"}, "BRK": {}} {
		if got, err := client.Repositories(t.Context(), project); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("Repositories(%s) = %#v, %v; want %#v", project, got, err, want)
		}
	}
	if got, err := client.Repositories(t.Context(), "NOSUCH"); err == nil || !strings.Contains(err.Error(), "PROJECT_NOT_FOUND") {
		t.Errorf("Repositories of a project Dispatch does not hold = %q, %v; want a failure naming PROJECT_NOT_FOUND", got, err)
	}
}
