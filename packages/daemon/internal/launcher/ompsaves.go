package launcher

import "time"

const ompSavesEvery = time.Second

type savesItself interface{ Unsaved() error }

func (m *manager) followSaves(active *child, program savesItself) {
	ticker := time.NewTicker(ompSavesEvery)
	defer ticker.Stop()
	for {
		select {
		case <-active.runEnded:
			return
		case now := <-ticker.C:
			m.conversationMissed(active, program.Unsaved(), now)
		}
	}
}
