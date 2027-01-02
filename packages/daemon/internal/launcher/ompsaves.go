package launcher

import "time"

const ompSavesEvery = time.Second

type savesItself interface {
	Unsaved() (since time.Time, why error)
}

func (m *manager) followSaves(active *child, program savesItself) {
	ticker := time.NewTicker(ompSavesEvery)
	defer ticker.Stop()
	for {
		select {
		case <-active.runEnded:
			return
		case now := <-ticker.C:
			_, missed := program.Unsaved()
			m.conversationMissed(active, missed, now, now)
		}
	}
}
