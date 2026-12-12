package daemon

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

func TestEachTransientAnswerIsAWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"dispatch transport", &dispatch.TransientError{Err: errors.New("offline")}, true},
		{"dispatch 503", &dispatch.Error{Status: 503, Message: "unavailable"}, true},
		{"app authentication", &appauth.TransientError{Err: errors.New("offline")}, true},
		{"github rate limit", &githubrest.Answer{RateLimited: true, RetryAfter: time.Minute}, true},
		{"no holder", notify.ErrNoHolder, true},
		{"network", &net.OpError{Op: "dial", Err: errors.New("offline")}, true},
		{"deadline", context.DeadlineExceeded, true},
		{"serialization", &pgconn.PgError{Code: "40001"}, true},
		{"shutdown", &pgconn.PgError{Code: "57P01"}, true},
		{"kubernetes outage", &apierrors.StatusError{ErrStatus: metav1.Status{Reason: metav1.StatusReasonServiceUnavailable, Code: 503}}, true},
		{"publish denied", notify.ErrPublishDenied{}, false},
		{"plain error", errors.New("x"), false},
		{"constraint", &pgconn.PgError{Code: "23505"}, false},
		{"invalid", &apierrors.StatusError{ErrStatus: metav1.Status{Reason: metav1.StatusReasonInvalid, Code: 422}}, false},
		{"webhook denial", &apierrors.StatusError{ErrStatus: metav1.Status{Reason: metav1.StatusReasonServiceUnavailable, Code: 503, Message: "admission webhook denied the request"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := outboxTransient(tc.err); got != tc.want {
				t.Errorf("outboxTransient(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}
