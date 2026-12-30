//go:build cgo

package main

const replayAccepted = "rollback replay accepted "

type previousWrite struct {
	Schema string
	Table  string
	Kind   string
	Column string
	At     string
}

func (write previousWrite) description() string { return "" }

func previousWrites(sources map[string]string) ([]previousWrite, error) { return nil, nil }

type cascadeSource struct {
	Schema   string
	Table    string
	Cascades bool
	Keys     []string
}

type parentFacts struct {
	Exists  bool
	Schema  string
	Table   string
	Columns []string
	Sources []cascadeSource
}

func judgeTrigger(trigger triggerCheck, tableExists bool) (string, error) { return "", nil }

func judgeForeignKey(fk foreignKeyCheck, childExists bool, parent parentFacts, writes []previousWrite) (string, error) {
	return "", nil
}
