package launcher

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func testExecAnswer(ctx context.Context, t *testing.T, r *actorRig, link *fakeActorLink, request shimwire.LauncherTestExec) shimwire.LauncherTestExecResult {
	t.Helper()
	if err := link.writer.WriteFrame(request); err != nil {
		t.Fatal(err)
	}
	for {
		frame := received(ctx, t, r.daemon.actor, r.done, "the answer of "+request.ID)
		if answer, ok := frame.(shimwire.LauncherTestExecResult); ok && answer.ID == request.ID {
			return answer
		}
	}
}
