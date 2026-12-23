package redial

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

const StillInterval = time.Minute

type Line int

const (
	Quiet Line = iota
	Failure
	Still
)

type Log struct {
	failures      int
	since, logged time.Time
	text          string
}

func (l *Log) Failed(now time.Time, err error) Line {
	text := textOf(err)
	l.failures++
	if l.failures == 1 {
		l.since = now
	}
	if l.failures == 1 || text != l.text {
		l.text, l.logged = text, now
		return Failure
	}
	if now.Sub(l.logged) < StillInterval {
		return Quiet
	}
	l.logged = now
	return Still
}

func (l *Log) Connected() { *l = Log{} }

func (l *Log) Failures() int { return l.failures }

func (l *Log) Since() time.Time { return l.since }

func textOf(err error) string {
	text := fmt.Sprint(err)
	var op *net.OpError
	if errors.As(err, &op) && op.Source != nil && op.Addr != nil {
		text = strings.Replace(text, op.Source.String()+"->", "", 1)
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		for _, prefix := range [...]string{"read udp ", "write udp ", "read tcp ", "write tcp "} {
			_, after, found := strings.Cut(dns.Err, prefix)
			if !found {
				continue
			}
			source, _, arrow := strings.Cut(after, "->")
			host, _, splitErr := net.SplitHostPort(source)
			ip, _, _ := strings.Cut(host, "%")
			if arrow && splitErr == nil && net.ParseIP(ip) != nil {
				text = strings.Replace(text, prefix+source+"->", prefix+net.JoinHostPort(host, "*")+"->", 1)
			}
			break
		}
	}
	return text
}
