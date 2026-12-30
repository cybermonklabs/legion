package shellprefix

import (
	"path/filepath"
	"regexp"
	"strings"
)

func For(dirs ...string) string {
	const sep, rest = string(filepath.ListSeparator), "__legion_path"
	steps := []string{rest + "=" + sep + "${PATH//" + sep + "/" + sep + sep + "}" + sep}
	for _, dir := range dirs {
		steps = append(steps, rest+"=${"+rest+"//"+sep+Literal(dir)+sep+"/}")
	}
	steps = append(steps,
		rest+"=${"+rest+"//"+sep+sep+"/"+sep+"}",
		rest+"=${"+rest+"#"+sep+"}",
		"PATH="+Literal(strings.Join(dirs, sep))+"${"+rest+":+"+sep+"${"+rest+"%"+sep+"}}",
		"unset "+rest,
		"hash -r",
	)
	return "set +e +u +o pipefail; " + strings.Join(steps, " && ") + " &&"
}

const LegionProgram = `"$(which legion)"`

func Literal(value string) string { return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'" }

var shellUnsafe = regexp.MustCompile(`[^A-Za-z0-9_./:-]`)

func Word(value string) string {
	if !shellUnsafe.MatchString(value) {
		return value
	}
	return Literal(value)
}

func Command(argv []string) string {
	words := make([]string, len(argv))
	for i, arg := range argv {
		words[i] = Word(arg)
	}
	return strings.Join(words, " ")
}
