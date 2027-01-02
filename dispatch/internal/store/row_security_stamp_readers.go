//go:build testhooks

package store

// asStored takes the keys of copied words and the placement by the writer as the row stores them.
type asStored struct{ stampReader }

func (asStored) copiedHomes(classes RowSecurityList, name string, _ RowSecurityParent) ([]rowHome, error) {
	return []rowHome{classes.storedHome(name)}, nil
}

func (asStored) writerHomes(classes RowSecurityList, name string) []rowHome {
	stored := classes.storedHome(name)
	stored.rows = classes[name].placedByWriter("")
	return []rowHome{stored}
}

func (asStored) unfilledCopies(func() (string, error)) (string, error) { return "", nil }

func (s asStored) outlives(classes RowSecurityList, name string) string {
	return classes.outlivesSource(name, s)
}

// afresh takes every key from the sources and the writer.
type afresh struct{ stampReader }

func (a afresh) home(edge RowSecurityParent, project, owner, parties, _ string) (string, string, string, string) {
	return a.stampReader.home(edge, project, owner, parties, "")
}

func (a afresh) copiedHomes(classes RowSecurityList, name string, edge RowSecurityParent) ([]rowHome, error) {
	return classes.sourceHomes(name, edge, a)
}

func (a afresh) writerHomes(classes RowSecurityList, name string) []rowHome {
	return []rowHome{classes.writtenHome(name, a)}
}

func (afresh) unfilledCopies(rows func() (string, error)) (string, error) { return rows() }

func (afresh) outlives(RowSecurityList, string) string { return "" }

// afreshWithCopies is afresh for a row whose stored copies have their targets already.
type afreshWithCopies struct{ afresh }

func (afreshWithCopies) unfilledCopies(func() (string, error)) (string, error) { return "", nil }

// unplaced reads as the server does, and places a row by its writer as the writer's session would today.
type unplaced struct{ inPlace }

func (u unplaced) writerHomes(classes RowSecurityList, name string) []rowHome {
	return []rowHome{classes.writtenHome(name, u)}
}
