package daemon

import (
	"os"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var faultNames = []string{"no-order", "composes-behind", "no-lock", "repeat-composed-again", "repeat-not-checked", "marks-lost", "news-dropped-with-words", "no-guidance", "retro-over-at-once", "look-ignores-message", "rest-not-started", "look-starts-stopped", "look-skips-failed", "fence-drops-news", "start-lifts-stop", "repeat-reads-again", "setting-alone", "typed-empty", "first-start-composes", "cut-start-drops-news"}

func startTextFault(name string) bool { return os.Getenv("START_TEXT_FAULT") == name }

func faultLock(held treelock.Scope) treelock.Scope {
	if startTextFault("no-lock") {
		return treelock.None()
	}
	return held
}
