package contracts

import (
	"encoding/json"
	"testing"
)

// A withdrawn receipt is a first receipt of the copy stream that names the withdrawn receipt's lower
// bound and epoch, marked withdrawn; it decodes as that, and the decoder refuses the mark on any other
// receipt: one of another stream or of no epoch, one with no receipt_first mark, and one that also
// names an accepted copy.
// Controls: without the withdrawn mark, the receipt with no receipt_first mark (main's receipt) and the one
// that names an accepted copy decode, so those two refusals are the mark's.
// Mutant: validate takes the mark on any receipt (the refusals decode; fails).
func TestAWithdrawnReceiptIsAFirstReceiptOfTheCopyStreamAlone(t *testing.T) {
	t.Parallel()
	_, body := githubFixtureBody(t, "recorded/workflow_job-completed.json")
	input := GithubEnvelopeInput{Event: GithubWorkflowJob, Delivery: "withdrawn-test", Body: body}
	const epoch int64 = 1797856935123456
	const subject = "envoy.ci.receipts.scrubbed-login-2.Hello-World.workflow_job.completed"
	copied := Envelope{Topic: "envoy.ci.copies.scrubbed-login-2.Hello-World.workflow_job.completed"}
	item, err := GitHubCIReceiptWithdrawn(input, 17, epoch)
	if err != nil {
		t.Fatal(err)
	}
	dedicated := GitHubCIReceiptForDispatch(copied, item)
	receipt, err := DecodeGitHubCIReceipt(subject, dedicated)
	if err != nil || !receipt.Withdrawn || !receipt.ReceiptFirst || receipt.CopyAccepted || receipt.RawStream != "ENVOY_CI_COPIES" ||
		receipt.RawEpoch != epoch || receipt.RawSequence != 17 || receipt.DeliveryGUID != "withdrawn-test" {
		t.Fatalf("decoded withdrawn receipt = %+v, %v", receipt, err)
	}
	for _, invalid := range []int64{0, -1} {
		if _, err := GitHubCIReceiptWithdrawn(input, 17, invalid); err == nil {
			t.Errorf("the withdrawal constructor accepted epoch %d", invalid)
		}
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(item.Payload), &fields); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name    string
		change  func(map[string]any)
		control bool
	}{
		{"with no receipt_first mark", func(f map[string]any) { delete(f, "receipt_first") }, true},
		{"that also names an accepted copy", func(f map[string]any) { f["copy_accepted"] = true }, true},
		{"of no copy stream epoch", func(f map[string]any) { delete(f, "raw_epoch") }, false},
		{"of another stream", func(f map[string]any) { f["raw_stream"] = "ENVOY_NOTIFICATIONS" }, false},
	} {
		for _, marked := range []bool{true, false} {
			changed := map[string]any{}
			for key, value := range fields {
				changed[key] = value
			}
			row.change(changed)
			if !marked {
				delete(changed, "withdrawn")
			}
			payload, err := json.Marshal(changed)
			if err != nil {
				t.Fatal(err)
			}
			refused := dedicated
			refused.Payload = string(payload)
			_, err = DecodeGitHubCIReceipt(subject, refused)
			switch {
			case marked && err == nil:
				t.Errorf("the decoder took a withdrawn receipt %s", row.name)
			case !marked && row.control && err != nil:
				t.Errorf("control: the receipt %s does not decode without the withdrawn mark: %v", row.name, err)
			}
		}
	}
}
