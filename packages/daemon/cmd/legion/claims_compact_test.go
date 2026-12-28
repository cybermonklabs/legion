package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

func TestClaimsCompactPostsToTheClaimsCompactRoute(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	if code, _, _ := d.claims(d.spawnArgs()...); code != 0 {
		t.Fatalf("spawn exited %d, want 0", code)
	}
	d.conns.Register(architectClaim, fake.NewConn())
	d.ready(architectClaim)

	out := d.succeed(append(append([]string{"compact"}, d.reach()...), "--claim", string(architectClaim))...)

	seen := d.lastOperatorRequest()
	wantOperatorRequest(t, seen, http.MethodPost, "/legion/v1/operator/claims/"+string(architectClaim)+"/compact")
	if len(seen.Body) != 0 {
		t.Fatalf("compact sent the body %q, want none", seen.Body)
	}
	if want := "compacted; whatever task the claim owed has gone again"; !strings.Contains(out, want) {
		t.Fatalf("compact stdout = %q, want it to say %q", out, want)
	}
}

func TestClaimsCompactPrintsWhyASessionWasNotCompacted(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)
	if code, _, _ := d.claims(d.spawnArgs()...); code != 0 {
		t.Fatalf("spawn exited %d, want 0", code)
	}
	conn := fake.NewConn()
	conn.RefuseCompact("Nothing to hand off (already compacted)")
	d.conns.Register(architectClaim, conn)
	d.ready(architectClaim)

	out := d.succeed(append(append([]string{"compact"}, d.reach()...), "--claim", string(architectClaim))...)

	if want := "not compacted: Nothing to hand off (already compacted); whatever task the claim owed has gone again"; !strings.Contains(out, want) {
		t.Fatalf("compact stdout = %q, want it to say %q", out, want)
	}
}

func TestClaimsCompactRequiresAClaim(t *testing.T) {
	t.Parallel()
	d := newOperatorDaemon(t)

	code, _, stderr := d.claims(append([]string{"compact"}, d.reach()...)...)

	if code != 2 || !strings.Contains(stderr, "--claim is required") {
		t.Fatalf("compact with no claim exited %d, stderr %q; want 2 naming --claim", code, stderr)
	}
	d.wantNothingReached()
}
