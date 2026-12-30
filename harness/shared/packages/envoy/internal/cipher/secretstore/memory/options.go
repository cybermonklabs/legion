package memory

type Options struct {
	Opened       func(w *Writer)
	Applied      func(call string)
	AfterReplace func()
}

func (Options) StoreID() string { return Backend{}.ID() }
