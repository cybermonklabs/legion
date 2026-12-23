//go:build unix

package memory_test

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACreateWaitingOnTheLockEndsWithItsDeadline(t *testing.T) {
	t.Run("control: the lock free", func(t *testing.T) {
		w, _ := openCreateWriter(t, memory.Options{})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := w.PrepareCreate("test/control", map[string]string{"tier": "agent"}).Store(ctx, "control-value"); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Describe(ctx, "test/control", secretstore.ReadOptions{}); err != nil {
			t.Fatalf("the created secret does not read: %v", err)
		}
	})
	t.Run("the lock held past the deadline", func(t *testing.T) {
		w, path := openCreateWriter(t, memory.Options{})
		lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		c := w.PrepareCreate("test/expired", nil)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- c.Store(ctx, "expired-value") }()
		got := testwait.Receive(t, "the create waiting on the lock to end at its deadline", done)
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("create with a held lock = %v; want deadline exceeded", got)
		}
		if _, err := w.Describe(t.Context(), "test/expired", secretstore.ReadOptions{}); !errors.Is(err, secretstore.ErrNotFound) {
			t.Errorf("lookup after the refused create = %v; want not found", err)
		}
		if unsettled := c.Unsettled(); unsettled != "" {
			t.Errorf("Unsettled = %q after a create that wrote nothing, want nothing", unsettled)
		}
	})
}
