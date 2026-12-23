package itemblocks

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A body whose lone carriage returns, read as line endings, make a line pmdoc's parse refuses - the
// leaf directive `::x` - is read by that parse with those CRs as text, a reading that holds no ask
// block. The browser reader reads them as line endings and draws the ask block, so the body check
// reads its own copy of the body that way (readerCopy) and refuses the body naming the block it
// names in the same body written with line feeds.
func TestLoneCRFallbackStillNeedsTheBodyReaderCopy(t *testing.T) {
	t.Parallel()
	const body = "a\r::x\r\r:::ask{#b1}\rWhich one?\r\r- A: first\r- B: second\r:::\r"
	legacy, err := pmdoc.Parse(body)
	if err != nil || pmdoc.HoldsAskBlock(legacy) {
		t.Fatalf("legacy read is not the expected accepted tree without an ask: %v", err)
	}
	if _, err := pmdoc.Parse(strings.ReplaceAll(body, "\r", "\n")); err == nil {
		t.Fatal("line-feed reading must refuse the leaf directive")
	}
	var decision, lineFeedDecision *DecisionBlock
	lineFeedErr := Check("body", strings.ReplaceAll(body, "\r", "\n"))
	err = Check("body", body)
	if !errors.As(lineFeedErr, &lineFeedDecision) || !errors.As(err, &decision) ||
		decision.Position != lineFeedDecision.Position || decision.Type != lineFeedDecision.Type {
		t.Fatalf("body check = %v, want the line-feed decision %v", err, lineFeedErr)
	}
	t.Logf("raw Parse accepts without an ask, LF Parse refuses, Check finds %+v", decision)
}
