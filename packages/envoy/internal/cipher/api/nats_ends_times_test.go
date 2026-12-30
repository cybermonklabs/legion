package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/openanswer"
)

// The caller of an end can be the account that it ends, so the whole call has to be over before that
// account's ten seconds are, and longer than the time in which any other answer of an ended caller closes.
func TestTheEndCallIsOverWithinTenSeconds(t *testing.T) {
	t.Parallel()
	const authorityEnds = 10 * time.Second
	if sum := endJudgeLimit + endBrokerLimit + endLoginLimit + endAnswerLimit; sum != endCallLimit || sum >= authorityEnds {
		t.Errorf("the steps of an end take up to %s and the call %s, want the same and less than %s", sum, endCallLimit, authorityEnds)
	}
	if others := openanswer.Every + openanswer.ReadLimit; endCallLimit <= others {
		t.Errorf("the end call lasts up to %s, want longer than the %s after which another answer of an ended caller closes", endCallLimit, others)
	}
}
