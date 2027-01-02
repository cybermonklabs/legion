package leakguard

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
)

const RefusalPrefix = "the shared public leak check could not be installed: "

const maxCauseBytes = 400

var oneLine = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

func Cause(what string, err error) string {
	sentence := what
	if !strings.HasPrefix(sentence, RefusalPrefix) {
		sentence = RefusalPrefix + sentence
	}
	if err != nil {
		sentence += ": " + err.Error()
	}
	sentence, _ = redact.Bytes(oneLine.Replace(storetext.FarSideText(sentence)), maxCauseBytes)
	return sentence
}
