package memory

type Options struct {
	Opened func(w *Writer)
	// Applied, when set, runs once a write of kind call ("create", "set", "tags", "delete" or
	// "restore") has changed the file, before the call answers, so a test can be the writer that
	// changes the secret between this one's write and its read-back.
	Applied func(call string)
	// AfterReplace, when set, runs each time a write's rename has put the file's new content in
	// place, before the write syncs the file's directory and reads the file back, so a test can
	// make either of those fail after the file was replaced.
	// The file's write lock stays held while the hook runs.
	AfterReplace func()
}

func (Options) StoreID() string { return Backend{}.ID() }
