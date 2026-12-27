package reaper

import "fmt"

// ReportOwn answers the drain's challenged observation of this generation's own pinned instance.
// The reaper holds that descriptor, so the reading is made by the process that owns the cgroup,
// and the first answer for a DrainID is kept and replayed for every later ask, including after
// this reaper has restarted. A retry can therefore never produce a second, different observation.
func (s *Supervisor) ReportOwn(c Challenge, generation, requestSeq int64) (Observation, error) {
	s.mu.Lock()
	instance := s.instance
	s.mu.Unlock()
	if instance == nil {
		return Observation{}, fmt.Errorf("%w: this generation pinned no cgroup", ErrNoInstance)
	}
	return s.Report(instance, c, generation, requestSeq)
}

// KillOwn ends every process of this generation's own cgroup, through the pinned descriptor. The
// reaper owns the instance, so the kill is made by the process the record names rather than by a
// caller holding a path.
func (s *Supervisor) KillOwn() error {
	s.mu.Lock()
	instance := s.instance
	s.mu.Unlock()
	if instance == nil {
		return fmt.Errorf("%w: this generation pinned no cgroup", ErrNoInstance)
	}
	return instance.Kill()
}

// Report asks this generation's reaper for the challenged observation of its own instance. The
// answer is the reaper's durable one, so a crash between the reading and its use is answered with
// the same observation rather than a fresh reading of a cgroup that has since changed.
func (c *Client) Report(challenge Challenge, generation, requestSeq int64) (Observation, error) {
	res, err := c.ask(request{
		Op: "report", Challenge: &challenge, Generation: generation, RequestSeq: requestSeq,
	})
	if err != nil {
		return Observation{}, err
	}
	if res.Report == nil {
		return Observation{}, fmt.Errorf("%w: the reaper answered no observation", ErrNoChallenge)
	}
	return *res.Report, nil
}

// Kill asks the reaper to end every process of its own cgroup.
func (c *Client) Kill() error {
	_, err := c.ask(request{Op: "kill"})
	return err
}

// Bind records and pins the cgroup instance this generation's children belong to. The path lets
// the reaper hold the descriptor itself, so every later reading and kill goes through the process
// that owns the instance.
func (c *Client) Bind(instance uint64, path string) error {
	_, err := c.ask(request{Op: "bind", Instance: instance, Path: path})
	return err
}
