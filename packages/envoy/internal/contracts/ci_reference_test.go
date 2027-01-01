package contracts

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestASessionReadsTheReferenceOfACICopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		fixture string
		want    native.CIReference
	}{
		{"status-example.json", native.CIReference{
			Repository: "example-org/Hello-World", HeadSHA: "6113728f27ae82c7b1a177c8d03f9e96e0adf246", Kind: "status", Action: "success", Context: "default",
		}},
		{"recorded/check_run-created.json", native.CIReference{
			Repository: "scrubbed-login-2/Hello-World", HeadSHA: "ec26c3e57ca3a959ca5aad62de7213c562f8c821", Kind: "check_run", Action: "created", ObjectID: 1000001,
		}},
		{"recorded/workflow_run-completed.json", native.CIReference{
			Repository: "scrubbed-login-1/octo-repo", HeadSHA: "3484a3fb816e0859fd6e1cea078d76385ff50625", Kind: GithubWorkflowRun, Action: "completed", ObjectID: 1000006, Attempt: 1,
		}},
		{"recorded/merge_group-checks_requested.json", native.CIReference{
			Repository: "scrubbed-login-1/octo-repo", HeadSHA: "2ffea6db159f6b6c47a24e778fb9ef40cf6b1c7d", Kind: "merge_group", Action: "checks_requested",
		}},
		{"pull-request-dequeued.json", native.CIReference{
			Repository: "example-org/example-repo", HeadSHA: "2222222222222222222222222222222222222222", Kind: "pull_request", Action: "dequeued", ObjectID: 42,
		}},
	} {
		t.Run(row.want.Kind, func(t *testing.T) {
			t.Parallel()
			raw, body := githubFixtureBody(t, row.fixture)
			input := GithubEnvelopeInput{Event: row.want.Kind, Delivery: ciTestDelivery, Body: body, EventID: "copy", TraceID: "t"}
			copied, ok := GithubCICopy(input, raw)
			if !ok {
				t.Fatal("UNKNOWN: the fixture's delivery has no copy")
			}
			receipt, err := GitHubCIReceiptForCopy(input, 7, 1)
			if err != nil {
				t.Fatalf("UNKNOWN: the fixture's delivery has no receipt: %v", err)
			}
			reference, err := GitHubCICopyReference(copied, receipt, 11)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := json.Marshal(reference)
			if err != nil {
				t.Fatal(err)
			}
			got, is, err := native.DecodeCIReference(copied.Topic, string(stored))
			if err != nil || !is || got != row.want {
				t.Errorf("a session reads %s as %+v (a reference: %t, error %v), want %+v", stored, got, is, err, row.want)
			}
		})
	}
}
