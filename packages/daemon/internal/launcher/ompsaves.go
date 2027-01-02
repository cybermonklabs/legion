package launcher

import "time"

const ompSavesEvery = time.Second

type savesItself interface {
	Unsaved() (since time.Time, why error)
}

func (m *manager) followSaves(active *child, program savesItself) {
	began := time.Now()
	ticker := time.NewTicker(ompSavesEvery)
	defer ticker.Stop()
	for {
		select {
		case <-active.runEnded:
			return
		case now := <-ticker.C:
			since, missed := program.Unsaved()
			if since.Before(began) || since.After(now) {
				since = now
			}
			m.conversationMissed(active, missed, since, now)
		}
	}
}
