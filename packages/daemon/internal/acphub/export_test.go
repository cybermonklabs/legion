package acphub

import "os"

func (h *Hub) KeepLines(bytes int64) { h.lines.most = bytes / keptParts }

func (h *Hub) FillDisk() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	full, err := os.OpenFile("/dev/full", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	newest := h.lines.parts[len(h.lines.parts)-1]
	err = newest.file.Close()
	newest.file = full
	return err
}

func (h *Hub) OpenFiles() (open int) {
	for _, p := range h.lines.parts {
		if _, err := p.file.Stat(); err == nil {
			open++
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
