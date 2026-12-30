package mergebot

func RestartForTest(b *Bot) { b.swept, b.sweep = nil, nil }

// LandMessageForTest is landMessage: the message of the squash commit that lands member m of s.
func LandMessageForTest(s Staging, m Member, urgent bool) string { return landMessage(s, m, urgent) }
