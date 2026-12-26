package catchup

import "time"

// SetPassEveryForTest sets how often s's own collection starts a pass, before s starts.
func SetPassEveryForTest(s *Service, every time.Duration) { s.passEvery = every }
