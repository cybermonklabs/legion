package wirekit

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/accesslog"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
)

type HeldRefusal struct {
	refusal    string
	code       apicode.Code
	callStatus int
}

// HoldRefusal keeps the refusal's name until the buffered answer is sent to the request's log.
func (a *HeldRefusal) HoldRefusal(name string) { a.refusal = name }

// RecordRefusalCode keeps the refusal's code until the buffered answer is sent, for a caller in this server that acts on
// the code (apirefusal.CodeRecorder).
func (a *HeldRefusal) RecordRefusalCode(code apicode.Code, callStatus int) {
	a.code, a.callStatus = code, callStatus
}

func (a *HeldRefusal) NoteRefusal(w http.ResponseWriter) {
	if a.refusal != "" {
		accesslog.NoteRefusal(w, a.refusal)
	}
	if a.code != (apicode.Code{}) {
		apirefusal.RecordCode(w, a.code, a.callStatus)
	}
}
