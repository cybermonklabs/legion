//go:build unix

package memory_test

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestACreateWaitingOnTheLockEndsWithItsDeadline(t *testing.T) {
	t.Run("control: the lock free", func(t *testing.T) {
		w, _ := openCreateWriter(t, memory.Options{})
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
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
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- c.Store(ctx, "expired-value") }()
		// The lock stays held until the row lets it go below, so a create that waited on it past its
		// deadline would not return: the wait fails naming it, however slow the machine.
		got := testwait.Receive(t, "the create waiting on the lock to end with its 30ms deadline", done)
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
			t.Fatal(err)
		}
		if got == nil {
			t.Fatal("the create whose deadline passed while it waited answered no error")
		}
		if _, err := w.Describe(context.Background(), "test/expired", secretstore.ReadOptions{}); err == nil {
			t.Errorf("the create answered %v, and the store holds its secret", got)
		}
		if unsettled := c.Unsettled(); unsettled != "" {
			t.Errorf("Unsettled = %q after a create that wrote nothing, want nothing", unsettled)
		}
	})
}
