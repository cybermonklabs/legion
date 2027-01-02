package reaper

import "fmt"

// ReportOwn answers the drain's challenged observation on the normal path. The emptiness it
// reports is the calls', not the instance's: this reaper lives inside the instance, so the
// instance's own `populated` is 1 while the reaper is alive and could never read empty here.
// What it proves instead is that admission is sealed, every child it started is gone, no
// descendant of one remains, and every call leaf reads empty.
//
// The first answer for a DrainID is kept and replayed for every later ask, including after this
// reaper has restarted, so a retry can never produce a second, different observation.
func (s *Supervisor) ReportOwn(c Challenge, generation, requestSeq int64) (Observation, error) {
	s.mu.Lock()
	instance := s.instance
	s.mu.Unlock()
	if instance == nil {
		return Observation{}, fmt.Errorf("%w: this generation pinned no cgroup", ErrNoInstance)
	}
	ended, err := s.callsEnded()
	if err != nil {
		return Observation{}, err
	}
	if ended {
		s.retireEndedLeaves()
	}
	return s.reportAs(instance, c, generation, requestSeq, ended)
}

// KillOwn ends every process of this generation's calls, one call leaf at a time, through the
// descriptors the reaper pinned. It never ends the session instance as a whole: the reaper may
// sit anywhere above those leaves, and a reaper killed by its own kill cannot report what it
// saw, so the evidence would die with the witness.
func (s *Supervisor) KillOwn() error { return s.KillCalls() }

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

// Seal closes admission for this generation, so no new call can be launched into it. The drain
// takes it before anything is ended: a reading taken while a call could still be launched proves
// nothing about the moment after it.
func (c *Client) Seal() error {
	_, err := c.ask(request{Op: "seal"})
	return err
}
