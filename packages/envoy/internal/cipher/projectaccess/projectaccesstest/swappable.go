package projectaccesstest

import (
	"context"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
)

type Swappable struct {
	mu     sync.Mutex
	client projectaccess.Access
}

func (s *Swappable) Serve(dispatch *Server) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.client = projectaccess.New(dispatch.URL, dispatch.Account, nil)
}

func (s *Swappable) current() projectaccess.Access {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.client
}

func (s *Swappable) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	return s.current().Access(ctx, project, person)
}

func (s *Swappable) MemberKind(ctx context.Context, person string) (string, error) {
	return s.current().MemberKind(ctx, person)
}

func (s *Swappable) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return s.current().States(ctx, projects)
}
