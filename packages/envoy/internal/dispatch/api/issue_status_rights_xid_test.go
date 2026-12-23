//go:build !race && testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

//nolint:paralleltest // the xid rig measures only in a test that runs alone in the process.
func TestXidWindowControllerClosesALegionChild(t *testing.T) {
	tracer := xidwindowtest.NewXidTracer()
	rig := newLegionStatusRigOn(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject}, tracer: tracer})
	requireTaken(t, "bind the status controller with P0 off", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
		controllerAPIPath(brokerTestProject), map[string]any{"session": nil, "status_session": childStatusController, "revision": 1}), http.StatusOK)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	child := rig.personIssue(t, map[string]any{"parent": root,
		"spec": "Context\n\n:::ask{#controller-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n"})
	awaitQuietDatabase(t, rig.database, true)
	caller := newBrokerCaller(t)
	token := liveNamedToken(caller.jkt)
	token.Session = childStatusController
	rig.broker.Says("closing-controller", token)
	request := caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+child.Key, "closing-controller", map[string]any{"status": "done"})
	response := httptest.NewRecorder()
	report := tracer.Measure(t, rig.database.Pool, func() {
		rig.handler.ServeHTTP(response, request.WithContext(xidwindowtest.MarkXid(request.Context())))
	})
	requireTaken(t, "controller closes the measured child", response, http.StatusOK)
	if err := report.Err(); err != nil {
		t.Error(err)
	}
	refuseAdvisoryReadsInXidWindow(t, report)
	var lockedAndClosed bool
	for _, window := range report.Windows {
		var locked, closed bool
		for _, statement := range window.Statements {
			sql := strings.ToLower(statement.SQL)
			locked = locked || (strings.Contains(sql, "project_controllers") && strings.Contains(sql, "status_session") && strings.Contains(sql, "for share"))
			closed = closed || strings.Contains(sql, "update issues set")
		}
		lockedAndClosed = lockedAndClosed || (locked && closed)
	}
	if !lockedAndClosed {
		t.Fatal("no measured close window contained both the controller row lock and the issue update")
	}
}
