package leakguardtest

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const RulesHost = "amber-kite.still-meadow.ts" + ".net"

const RulesHostClass = "names a machine of the invented tailnet"

const AllowedHost = "example.still-meadow.ts" + ".net"

const (
	PairName  = "velloran"
	PairWord  = "mistgrove"
	PairClass = "names the invented pair on one line"
)

const (
	Word          = "thimbleroot"
	WordClass     = "names the invented word"
	WordPathClass = "names the invented word in its path"
)

const AllowedPath = "vendor/glasswing/bundle.js"

const Rules = `# leakguardtest's fixture rules, of invented names.
title = "leakguardtest fixture rules"

# A machine of the invented tailnet, and the example machine it allows.
[[rules]]
id = "host_rule"
description = "` + RulesHostClass + `"
regex = '''(?i)[[:alnum:]-]+[.]still-meadow[.]ts[.]net([^[:alnum:]]|$)'''

  [[rules.allowlists]]
  description = "the example machine names nothing"
  regexTarget = "match"
  regexes = ['''(?i)^example[.]still-meadow[.]ts[.]net[^[:alnum:]]?$''']

# The invented pair, on one line.
[[rules]]
id = "pair_rule"
description = "` + PairClass + `"
regex = '''(?i)velloran[^\n]*mistgrove'''

# The invented word, as a word, except in the vendored file.
[[rules]]
id = "word_rule"
description = "` + WordClass + `"
regex = '''(?i)(^|[^[:alnum:]])thimbleroot([^[:alnum:]]|$)'''

  [[rules.allowlists]]
  description = "the vendored file's own use of the word"
  paths = ['''^vendor/glasswing/bundle[.]js$''']

# The invented word in a file's path.
[[rules]]
id = "word_path_rule"
description = "` + WordPathClass + `"
path = '''(?i)thimbleroot'''
`

func WriteRules(t testing.TB, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "private-name-rules.toml")
	if err := os.WriteFile(path, []byte(Rules), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func PaddedTo(content string, size int) string {
	return content + "# " + strings.Repeat("x", size-len(content)-len("# \n")) + "\n"
}

func ReportLine(record, class, match string, line int, text string) string {
	return record + ": " + class + ": matched " + strconv.Quote(match) + " on line " + strconv.Itoa(line) + ": " + strconv.Quote(text)
}
