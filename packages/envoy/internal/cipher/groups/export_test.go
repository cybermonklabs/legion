package groups

import "time"

// SetEvery makes Run read at every tick of every, so a test sees ticks without waiting an hour.
func SetEvery(r *Reader, every time.Duration) { r.every = every }

func SetReadTimeout(r *Reader, timeout time.Duration) { r.readTimeout = timeout }

func (r *Reader) HasMember(group, login string) bool {
	listed, fresh := r.Membership(group, login)
	return listed && fresh
}

func (r *Reader) Fresh(group string) bool {
	_, fresh := r.Membership(group, "")
	return fresh
}
