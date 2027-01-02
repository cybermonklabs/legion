package api

import (
	"encoding/base64"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func podToken(uid string) string {
	payload := base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, `{"exp":4102444800,"pod":%q}`, uid))
	return "eyJhbGciOiJSUzI1NiJ9." + payload + ".signature-of-" + uid
}

func (h *harness) hello(token claim.Token, uid, thumbprint string) {
	h.t.Helper()
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.StreamHello{
		Claim: token, Generation: m.Claim().Generation,
		AgentSecrets: &supervise.AgentSecretsIdentity{Thumbprint: thumbprint, PodToken: podToken(uid)},
	}); err != nil {
		h.t.Fatalf("the hello of %s: %v", token, err)
	}
}

func (h *harness) connected(token claim.Token, uid string) *fake.Conn {
	conn := fake.NewConn()
	conn.SetAgentSecretsToken(podToken(uid) + "-read-again")
	h.conns.Register(token, conn)
	return conn
}
