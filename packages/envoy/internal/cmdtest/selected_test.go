package cmdtest

import (
	"flag"
	"testing"
)

func TestSelectedTopLevelHonorsTestFlags(t *testing.T) {
	// Not parallel: it changes the process-wide test.run, test.skip, test.list and test.count flags.
	flagNames := []string{"test.run", "test.skip", "test.list", "test.count"}
	for _, name := range flagNames {
		value := flag.Lookup(name).Value
		before := value.String()
		t.Cleanup(func() {
			if err := value.Set(before); err != nil {
				t.Errorf("restore %s to %q: %v", name, before, err)
			}
		})
	}

	const candidate = "TestSelected"
	for _, row := range []struct {
		name                   string
		run, skip, list, count string
		want                   bool
	}{
		{name: "empty patterns select", run: "", skip: "", list: "", count: "1", want: true},
		{name: "matching run selects", run: "^TestSelected$", skip: "", list: "", count: "1", want: true},
		{name: "nonmatching run does not select", run: "^TestOther$", skip: "", list: "", count: "1", want: false},
		{name: "malformed run does not select", run: "[", skip: "", list: "", count: "1", want: false},
		{name: "nonmatching skip leaves run selected", run: "^TestSelected$", skip: "^TestOther$", list: "", count: "1", want: true},
		{name: "matching skip takes precedence over run", run: "^TestSelected$", skip: "^TestSelected$", list: "", count: "1", want: false},
		{name: "malformed skip does not select", run: "^TestSelected$", skip: "[", list: "", count: "1", want: false},
		{name: "list mode never selects even a matching run", run: "^TestSelected$", skip: "", list: "^TestOther$", count: "1", want: false},
		{name: "zero count does not select", run: "^TestSelected$", skip: "", list: "", count: "0", want: false},
		{name: "repeated count still selects", run: "^TestSelected$", skip: "", list: "", count: "2", want: true},
		{name: "subtest run falls back to no prewarm", run: "^TestSelected$/^child$", skip: "", list: "", count: "1", want: false},
		{name: "subtest skip does not skip the top level", run: "^TestSelected$", skip: "^TestSelected$/^child$", list: "", count: "1", want: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			for i, setting := range []string{row.run, row.skip, row.list, row.count} {
				if err := flag.Lookup(flagNames[i]).Value.Set(setting); err != nil {
					t.Fatalf("set %s to %q: %v", flagNames[i], setting, err)
				}
			}
			if got := SelectedTopLevel(candidate); got != row.want {
				t.Errorf("SelectedTopLevel(%q) with run=%q skip=%q list=%q count=%s = %t, want %t", candidate, row.run, row.skip, row.list, row.count, got, row.want)
			}
		})
	}
}
