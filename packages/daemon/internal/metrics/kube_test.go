package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestKubeRequestRejectsUnknownLabels(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	r.KubeRequest(KubePurpose("credential"), KubeTrigger("clock"), "update", "secrets", 409, time.Second)
	r.KubeRequest(KubePurpose("INFRA-1"), KubeTrigger("clock"), "update", "secrets", 200, time.Second)
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	if !strings.Contains(body, "\n"+`legion_kube_requests_total{code="409",project="TEST",purpose="credential",resource="secrets",trigger="clock",verb="update"} 1`+"\n") {
		t.Fatal("valid Kubernetes attempt was not counted")
	}
	if strings.Contains(body, "INFRA-1") {
		t.Fatal("unknown purpose leaked into a label")
	}
}
