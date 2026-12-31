package testnats

import (
	"bufio"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// RefusingProxy is a CutProxy before a server whose user may not publish on some subjects. A client's
// publish on one of them reaches no server: the client gets a permissions violation and no answer,
// as from a server that refuses it, and the proxy counts it.
type RefusingProxy struct {
	*CutProxy
	mu      sync.Mutex
	refuses map[string]bool
	refused map[string]int
}

// NewRefusingProxy starts a RefusingProxy that refuses the publishes on subjects.
func NewRefusingProxy(t testing.TB, upstream string, subjects ...string) *RefusingProxy {
	t.Helper()
	p := &RefusingProxy{refuses: map[string]bool{}, refused: map[string]int{}}
	for _, subject := range subjects {
		p.refuses[subject] = true
	}
	p.CutProxy = newCutProxy(t, upstream, p.relay)
	return p
}

// Refuse refuses the publishes on subject from now on.
func (p *RefusingProxy) Refuse(subject string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuses[subject] = true
}

// Allow forwards the publishes on subject again.
func (p *RefusingProxy) Allow(subject string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.refuses, subject)
}

// Refused is the number of publishes on subject that the proxy refused.
func (p *RefusingProxy) Refused(subject string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refused[subject]
}

func (p *RefusingProxy) refuse(subject string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.refuses[subject] {
		return false
	}
	p.refused[subject]++
	return true
}

func (p *RefusingProxy) relay(client, server net.Conn) {
	var writing sync.Mutex
	tell := func(frame []byte) error {
		writing.Lock()
		defer writing.Unlock()
		_, err := client.Write(frame)
		return err
	}
	go func() {
		defer server.Close()
		forwardFrames(client, func(operation, subject string, frame []byte) error {
			if strings.HasSuffix(operation, "PUB") && p.refuse(subject) {
				return tell([]byte("-ERR 'Permissions Violation for Publish to \"" + subject + "\"'\r\n"))
			}
			_, err := server.Write(frame)
			return err
		})
	}()
	go func() {
		defer client.Close()
		forwardFrames(server, func(_, _ string, frame []byte) error { return tell(frame) })
	}()
}

func forwardFrames(from io.Reader, take func(operation, subject string, frame []byte) error) {
	reader := bufio.NewReader(from)
	for {
		frame, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		var operation, subject string
		if fields := strings.Fields(string(frame)); len(fields) > 2 {
			switch fields[0] {
			case "PUB", "HPUB", "MSG", "HMSG":
				operation, subject = fields[0], fields[1]
				size, err := strconv.Atoi(fields[len(fields)-1])
				if err != nil {
					return
				}
				payload := make([]byte, size+len("\r\n"))
				if _, err := io.ReadFull(reader, payload); err != nil {
					return
				}
				frame = append(frame, payload...)
			}
		}
		if take(operation, subject, frame) != nil {
			return
		}
	}
}
