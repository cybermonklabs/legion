package testwait

import (
	"context"
	"sync"
)

type PassedDeadline struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func NewPassedDeadline() *PassedDeadline {
	return &PassedDeadline{Context: context.Background(), done: make(chan struct{})}
}

func (d *PassedDeadline) Pass() { d.once.Do(func() { close(d.done) }) }

func (d *PassedDeadline) Done() <-chan struct{} { return d.done }

func (d *PassedDeadline) Err() error {
	select {
	case <-d.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
