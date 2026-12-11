package store

func OnCommit(f func()) { f() }

func allowed() {
	OnCommit(func() {})
}
