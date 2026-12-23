package secretstore

import (
	"context"
	"strconv"
	"time"
)

const DefaultCallDeadline = 60 * time.Second

type CallDeadline time.Duration

func (d CallDeadline) length() time.Duration {
	if d > 0 {
		return time.Duration(d)
	}
	return DefaultCallDeadline
}

func (d CallDeadline) Bound(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d.length())
}

func (d CallDeadline) String() string {
	if t := d.length(); t >= time.Second && t%time.Second == 0 {
		return strconv.FormatInt(int64(t/time.Second), 10) + "s"
	}
	return d.length().String()
}
