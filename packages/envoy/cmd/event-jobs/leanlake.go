package main

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
)

type lakeLibrary struct{ dir, module string }

type lakeDependency struct {
	Type       string `json:"type"`
	Name       string `json:"name"`
	Dir        string `json:"dir"`
	ConfigFile string `json:"configFile"`
}

func lakeDependencies(manifest []byte) ([]lakeDependency, bool) {
	var fields map[string]json.RawMessage
	var dependencies []lakeDependency
	if json.Unmarshal(manifest, &fields) != nil || json.Unmarshal(fields["packages"], &dependencies) != nil || dependencies == nil {
		return nil, false
	}
	return dependencies, true
}

type lakeTarget struct {
	name, srcDir string
	modules      []string
}

func lakeLibraries(dir, file string, config []byte) ([]lakeLibrary, bool) {
	read := lakeTOML
	if path.Ext(file) == ".lean" {
		read = lakeDSL
	}
	srcDir, targets, known := read(config)
	if !known {
		return nil, false
	}
	var libraries []lakeLibrary
	for _, target := range targets {
		if len(target.modules) == 0 {
			target.modules = []string{target.name}
		}
		at := path.Join(dir, srcDir, target.srcDir)
		if at == ".." || strings.HasPrefix(at, "../") || path.IsAbs(srcDir) || path.IsAbs(target.srcDir) {
			return nil, false
		}
		for _, module := range target.modules {
			if module == "" {
				return nil, false
			}
			if library := (lakeLibrary{dir: at, module: module}); !slices.Contains(libraries, library) {
				libraries = append(libraries, library)
			}
		}
	}
	return libraries, true
}

func lakeDSL(config []byte) (srcDir string, targets []lakeTarget, known bool) {
	var words []leanToken
	lexer := leanLexer{rest: config, opensLine: true}
	for token := lexer.next(false); token.kind != leanEnd; token = lexer.next(false) {
		if token.kind != leanBlank {
			words = append(words, token)
		}
	}
	text := func(i int) string {
		if i < len(words) {
			return string(words[i].text)
		}
		return ""
	}
	starts := func(i int) bool {
		return i >= len(words) || words[i].opensLine
	}
	for i := 0; i < len(words); {
		command := text(i)
		if !words[i].opensLine {
			return "", nil, false
		}
		switch command {
		case "import", "open", "require", "@[":
			for i++; !starts(i); i++ {
				if slices.Contains([]string{"package", "lean_lib", "lean_exe"}, text(i)) {
					return "", nil, false
				}
			}
			continue
		case "package", "lean_lib", "lean_exe":
		default:
			return "", nil, false
		}
		target := lakeTarget{name: string(leanPlainName([]byte(text(i + 1))))}
		if i++; starts(i) || !words[i].isName() {
			return "", nil, false
		}
		if i++; !starts(i) {
			if text(i) != "where" {
				return "", nil, false
			}
			i++
		}
		for !starts(i) {
			field := string(leanPlainName([]byte(text(i))))
			if starts(i+1) || !words[i].isName() || words[i+1].kind != leanDefine {
				return "", nil, false
			}
			value := i + 2
			for i = value; !starts(i) && (starts(i+1) || words[i+1].kind != leanDefine); i++ {
			}
			switch field {
			case "srcDir":
				atom, plain := leanAtom(words[min(value, len(words)-1)])
				if i != value+1 || !plain {
					return "", nil, false
				}
				if command == "package" {
					srcDir = atom
				} else {
					target.srcDir = atom
				}
			case "roots", "globs", "root":
				modules, plain := lakeModules(words[value:i])
				if !plain {
					return "", nil, false
				}
				target.modules = append(target.modules, modules...)
				if field == "globs" {
					target.modules = append(target.modules, target.name)
				}
			}
		}
		if command != "package" {
			targets = append(targets, target)
		}
	}
	return srcDir, targets, true
}

func lakeModules(value []leanToken) (modules []string, plain bool) {
	for _, token := range value {
		text := string(token.text)
		switch {
		case strings.HasPrefix(text, "`") && len(text) > 1:
			modules = append(modules, strings.TrimLeft(text, "`"))
		case slices.Contains([]string{"#", "[", "]", ",", ".", "submodules", "andSubmodules", "one", "Glob.submodules", "Glob.andSubmodules", "Glob.one"}, text):
		default:
			return nil, false
		}
	}
	return modules, len(modules) > 0
}

type tomlValue struct {
	texts  []string
	opaque bool
}

func lakeTOML(config []byte) (srcDir string, targets []lakeTarget, known bool) {
	r := tomlReader{rest: string(config)}
	section, fields := "", map[string]tomlValue{}
	finish := func() bool {
		text := func(key string) (string, bool) {
			value, set := fields[key]
			if !set {
				return "", true
			}
			if value.opaque || len(value.texts) != 1 {
				return "", false
			}
			return value.texts[0], true
		}
		at, ok := text("srcDir")
		switch {
		case !ok:
			return false
		case section == "":
			srcDir = at
		case section == "lean_lib" || section == "lean_exe":
			target := lakeTarget{srcDir: at}
			if target.name, ok = text("name"); !ok {
				return false
			}
			for _, key := range []string{"root", "roots", "globs"} {
				value, set := fields[key]
				if set && value.opaque {
					return false
				}
				for _, module := range value.texts {
					target.modules = append(target.modules, strings.TrimSuffix(strings.TrimSuffix(module, ".+"), ".*"))
				}
				if set && key == "globs" {
					target.modules = append(target.modules, target.name)
				}
			}
			targets = append(targets, target)
		}
		return true
	}
	for r.skip(true); r.rest != ""; r.skip(true) {
		if strings.HasPrefix(r.rest, "[") {
			if !finish() {
				return "", nil, false
			}
			list := strings.HasPrefix(r.rest, "[[")
			open, end := "[", "]"
			if list {
				open, end = "[[", "]]"
			}
			r.rest = r.rest[len(open):]
			section, fields = r.bare(), map[string]tomlValue{}
			if section == "" || !r.take(end) || !list && (section == "lean_lib" || section == "lean_exe") {
				return "", nil, false
			}
		} else {
			key := r.bare()
			r.skip(false)
			if _, again := fields[key]; again || key == "" || strings.HasPrefix(key, "lean_") || !r.take("=") {
				return "", nil, false
			}
			value, plain := r.value()
			if !plain {
				return "", nil, false
			}
			fields[key] = value
		}
		if r.skip(false); r.rest != "" && !strings.HasPrefix(r.rest, "\n") {
			return "", nil, false
		}
	}
	return srcDir, targets, finish()
}

type tomlReader struct{ rest string }

func (r *tomlReader) skip(lines bool) {
	blanks := " \t\r"
	if lines {
		blanks += "\n"
	}
	for {
		r.rest = strings.TrimLeft(r.rest, blanks)
		if !strings.HasPrefix(r.rest, "#") {
			return
		}
		r.rest = r.rest[max(strings.IndexByte(r.rest+"\n", '\n'), 0):]
	}
}

func (r *tomlReader) take(text string) bool {
	rest, ok := strings.CutPrefix(r.rest, text)
	r.rest = rest
	return ok
}

func (r *tomlReader) bare() string {
	end := strings.IndexFunc(r.rest, func(c rune) bool {
		return !(c == '_' || c == '-' || c == '.' || c == '+' || c == ':' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z')
	})
	if end < 0 {
		end = len(r.rest)
	}
	text := r.rest[:end]
	r.rest = r.rest[end:]
	return text
}

func (r *tomlReader) value() (value tomlValue, plain bool) {
	r.skip(false)
	if r.rest == "" {
		return value, false
	}
	switch quote := r.rest[0]; quote {
	case '"', '\'':
		text, rest, closed := strings.Cut(r.rest[1:], string(quote))
		r.rest = rest
		return tomlValue{texts: []string{text}}, closed && !strings.ContainsAny(text, "\\\n")
	case '[':
		for r.rest = r.rest[1:]; ; {
			if r.skip(true); r.take("]") {
				return value, true
			}
			item, plain := r.value()
			if !plain {
				return value, false
			}
			value.texts, value.opaque = append(value.texts, item.texts...), value.opaque || item.opaque
			if r.skip(true); !r.take(",") && !strings.HasPrefix(r.rest, "]") {
				return value, false
			}
		}
	case '{':
		for r.rest = r.rest[1:]; ; {
			if r.skip(true); r.take("}") {
				return tomlValue{opaque: true}, true
			}
			key := r.bare()
			if r.skip(false); key == "" || !r.take("=") {
				return value, false
			}
			if _, plain := r.value(); !plain {
				return value, false
			}
			if r.skip(true); !r.take(",") && !strings.HasPrefix(r.rest, "}") {
				return value, false
			}
		}
	}
	return tomlValue{opaque: true}, r.bare() != ""
}
