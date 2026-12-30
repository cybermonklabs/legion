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
