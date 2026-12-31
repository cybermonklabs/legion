package acphub

import "os"

type File = file

func (h *Hub) KeepLines(bytes int64) { h.lines.most = bytes / keptParts }

func (h *Hub) KeepOn(create func() (File, error)) { h.lines.create = create }

func (h *Hub) OpenFiles() (open int) {
	for _, p := range h.lines.parts {
		if held, ok := p.file.(*os.File); ok {
			if _, err := held.Stat(); err == nil {
				open++
			}
		}
	}
	return open
}

func (h *Hub) Held() (parts, index, state int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.lines.parts {
		index += len(p.ends)
	}
	return len(h.lines.parts), index, len(h.state)
}
