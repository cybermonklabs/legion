package memory

// Options are what a test sees of the writer OpenWriter opens, a secretstore.StoreOptions keyed
// "memory". The memory store reaches no network and signs in nobody, so each field left unset is
// none: main passes no options.
type Options struct {
	// Opened is handed the writer OpenWriter opens.
	Opened func(w *Writer)
	// Applied, when set, runs once a write of kind call ("create", "set", "tags", "delete" or
	// "restore") has changed the file, before the call answers, so a test can be the writer that
	// changes the secret between this one's write and its read-back.
	Applied func(call string)
}

// StoreID is the memory store's ID, Backend.ID.
func (Options) StoreID() string { return Backend{}.ID() }
