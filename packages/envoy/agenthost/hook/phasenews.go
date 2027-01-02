package hook

func (r *Run) prepareCodexHookNews(parent *managedParent, inbox, entry, messageID, turnID, reservation string) (bool, error) {
	return false, nil
}

func (r *Run) releaseCodexHookTake(parent *managedParent, inbox, entry, reservation string) error {
	return nil
}

func (r *Run) returnCodexHookTake(parent *managedParent, inbox, entry, reservation string) error {
	return nil
}

func (r *Run) completeCodexHookOutput(parent *managedParent, inbox string, entries []string, digest, reservation string, updateMark *string) error {
	return nil
}

func codexHookContextDigest(context string) string { return "" }
