package acphub

func (h *Hub) KeepLines(bytes int64) { h.lines.most = bytes / keptParts }
