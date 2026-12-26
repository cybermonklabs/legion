package catchup

import "github.com/sjawhar/envoy/internal/bus"

// AnswerClientForTest is s's answering client, on whose connection Start adds the endpoints, nil
// before Start dials it.
func AnswerClientForTest(s *Service) *bus.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.answer
}
