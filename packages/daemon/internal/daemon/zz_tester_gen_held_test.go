package daemon

import "github.com/sjawhar/legion/daemon/internal/intake"

func genHeldBy(g *genRig, after int64) string {
	g.t.Helper()
	held, err := intake.TaskRootStartHeldBy(g.t.Context(), g.w.dispatch.EventsPage, xpRoot, after, g.board.revision(xpRoot))
	if err != nil {
		return err.Error()
	}
	if held == nil {
		return ""
	}
	return held.By
}
