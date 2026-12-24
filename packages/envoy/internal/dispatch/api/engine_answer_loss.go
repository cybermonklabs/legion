//go:build engineanswerloss

package api

import (
	"net/http"
	"os"
	"strings"
	"sync"
)

var engineAnswerLoss = struct {
	sync.Mutex
	armed map[string]bool
}{armed: map[string]bool{}}

func init() {
	for kind := range strings.SplitSeq(os.Getenv("DISPATCH_ENGINE_ANSWER_LOSS"), ",") {
		if kind != "" {
			engineAnswerLoss.armed[kind] = true
		}
	}
}

func loseEngineAnswer(kind string) {
	engineAnswerLoss.Lock()
	armed := engineAnswerLoss.armed[kind]
	delete(engineAnswerLoss.armed, kind)
	engineAnswerLoss.Unlock()
	if armed {
		panic(http.ErrAbortHandler)
	}
}
