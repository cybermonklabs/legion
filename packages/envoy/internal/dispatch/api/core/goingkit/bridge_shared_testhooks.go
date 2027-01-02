//go:build testhooks

package goingkit

import (
	"context"
	"sync"
	"time"

	pgx "github.com/jackc/pgx/v5"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type GoingRouteMutationFieldsForTest struct {
	Item     string
	Keep     func(context.Context, pgx.Tx, GoingKept) error
	Sequence *int
}

func NewGoingRouteMutationForTest(f GoingRouteMutationFieldsForTest) *GoingRouteMutation {
	return &GoingRouteMutation{Item: f.Item, Keep: f.Keep, Sequence: f.Sequence}
}

type GoingEventForTest = GoingEvent

type GoingGrantFieldsForTest struct {
	Expires    *time.Time
	Generation *int64
	Kind       string
	Login      string
}

const GoingGrantSignInForTest = GoingGrantSignIn

var GoingMutationForTest = GoingMutation

func GoingRoutePathForTest(v *GoingRoute) map[string]string { return v.Path }

func NewGoingGrantForTest(f GoingGrantFieldsForTest) *GoingGrant {
	return &GoingGrant{Expires: f.Expires, Generation: f.Generation, Kind: f.Kind, Login: f.Login}
}

func GoingRunReadersByRunForTest(v *GoingRunReaders) map[string]int { return v.byRun }

func GoingRunReadersMuForTest(v *GoingRunReaders) *sync.Mutex { return &v.mu }
