package agentrun

// HeldMessages gives how many messages the runner holds in memory, and the size of their turns' prompts.
func HeldMessages(orders Orders) (n, size int) {
	r := orders.(*runner)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.messages {
		n++
		if m.turn == nil {
			continue
		}
		for _, b := range m.turn.blocks {
			if b.Text != nil {
				size += len(b.Text.Text)
			}
		}
	}
	return n, size
}
