package intake

//ci:reads packages/envoy/internal/intake/processor/testdata/settlement.golden.json TestTheProcessorsSettlementDecodesAsAChecksFact os.ReadFile of the settlement webhook intake's processor published (../../../envoy/internal/intake/processor/testdata)

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// The settled checks envelope webhook intake's processor published, which Envoy's test writes
// (TestEveryReaderOfTheSettlementDecodesTheFieldsItReads in
// packages/envoy/internal/intake/processor), decodes through the daemon's own decode of a
// settlement (decodeChecks) to a checks fact, with no field it reads left unread and no refusal.
func TestTheProcessorsSettlementDecodesAsAChecksFact(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "envoy", "internal", "intake", "processor", "testdata", "settlement.golden.json"))
	if err != nil {
		t.Fatalf("read the processor's settlement: %v", err)
	}
	var envelope struct {
		Topic   string `json:"topic"`
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode the processor's settlement: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &fields); err != nil {
		t.Fatalf("decode the settlement's payload: %v", err)
	}
	var repo string
	if err := json.Unmarshal(fields["repo"], &repo); err != nil {
		t.Fatalf("the settlement's repo: %v", err)
	}
	fact, unread, refused := decodeChecks(envelope.Topic, ghrepo.MustParse(repo), nil, fields)
	if refused != "" {
		t.Fatalf("the daemon refuses the processor's settlement: %s", refused)
	}
	if len(unread) != 0 {
		t.Fatalf("the daemon left fields of the processor's settlement unread: %q", unread)
	}
	if fact == nil {
		t.Fatal("the processor's settlement decodes to no fact")
	}
}
