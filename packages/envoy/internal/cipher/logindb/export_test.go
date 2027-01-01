package logindb

func (w *Writes) Waiting() int {
	w.together.mu.Lock()
	defer w.together.mu.Unlock()
	if w.together.next == nil {
		return 0
	}
	return len(w.together.next.asked)
}
