package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *server) documentSocketHandler(socket documents.DocumentSocket) http.Handler {
	process := ""
	if named, ok := socket.(interface{ ProcessName() string }); ok {
		process = named.ProcessName()
	}
	room := (&apiaccess.Server{Server: s.Server}).HoldUntilPrivate("GET "+core.DocumentSocketPattern, s.documentSocketViewer, s.writeSocketRefusal,
		s.seenDocumentSocket(documents.PlanDocumentSocket{DocumentSocket: socket, Server: s.Server}))
	checks := s.whileCallerResolves((&documents.Server{Server: s.Server}).DocumentSocketStillResolves, (&documents.Server{Server: s.Server}).DocumentSocketStillReadsRoom, room)
	caller := (&documents.Server{Server: s.Server}).DecideDocumentSocketCaller(s.refuseUnstorableParameters(core.DocumentSocketPattern, checks))
	decide := s.decideBrokerToken(trackTransactions(s.socketGate(core.DocumentSocketPattern, caller)))
	serve := s.trackBrokerSocketKept(s.timeAuth(decide))
	return NameCaller(accesslog.HandlerOn(core.DocumentSocketPattern, documents.NameDocumentSocketProcess(process, serve), s.Clock(), s.Deps.Logger, s.Deps.Shares))
}
