package pg

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type Class string

const (
	ClassFacts     Class = "facts"
	ClassOutbox    Class = "outbox"
	ClassAPI       Class = "api"
	ClassSupervise Class = "supervise"
	ClassBoot      Class = "boot"
	ClassHold      Class = "hold"
	ClassSessions  Class = "sessions"
	ClassUnmarked  Class = "unmarked"
)

type ClassSpec struct {
	Name   Class
	Pooled bool
}

var ClassTable = [...]ClassSpec{
	{Name: ClassFacts, Pooled: true},
	{Name: ClassOutbox, Pooled: true},
	{Name: ClassAPI, Pooled: true},
	{Name: ClassSupervise, Pooled: true},
	{Name: ClassBoot, Pooled: true},
	{Name: ClassHold},
	{Name: ClassSessions},
	{Name: ClassUnmarked, Pooled: true},
}

type classKey struct{}

func Track(ctx context.Context, class Class) context.Context {
	return InClass(poolguard.WithTransactionTracking(ctx), class)
}

func Worker(ctx context.Context, class Class) context.Context {
	return InClass(ForConcurrentWorker(ctx), class)
}

func InClass(ctx context.Context, class Class) context.Context {
	return context.WithValue(ctx, classKey{}, class)
}

func ClassOf(ctx context.Context) Class {
	if class, ok := ctx.Value(classKey{}).(Class); ok {
		return class
	}
	return ClassUnmarked
}
