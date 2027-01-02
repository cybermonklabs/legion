package wirekit

import (
	"strings"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/reviewer"
)

func AskRewriteBound() time.Duration {
	return 2*reviewer.DefaultTimeout + time.Minute
}

func KeptSentences(kept []string) string {
	sentences := make([]string, 0, len(kept))
	for _, name := range kept {
		if sentence := reviewer.Keep(name).Sentence(); sentence != "" {
			sentences = append(sentences, sentence)
		}
	}
	return strings.Join(sentences, " ")
}
