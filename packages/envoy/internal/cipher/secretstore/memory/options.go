package memory

type Options struct {
	Opened func(w *Writer)
	// Applied, when set, runs once a write of kind call ("create", "set", "tags", "delete" or
	// "restore") has changed the file, before the call answers, so a test can be the writer that
	// changes the secret between this one's write and its read-back.
	Applied func(call string)
}

func (Options) StoreID() string { return Backend{}.ID() }
