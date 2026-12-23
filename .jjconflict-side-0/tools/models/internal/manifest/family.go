package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const ShardToken = "{shard}"

func (v validator) family(in object, kind, field string, names set) error {
	if _, err := v.fields(in, field, "family path shards depth use timeout", "generate"); err != nil {
		return err
	}
	if err := v.unique(in.get("family"), names, field+".family", pattern{}); err != nil {
		return err
	}
	if in.text("use") != "tlc-main" {
		return v.error(field+".use", "expected tlc-main for a family")
	}
	if kind != "quint" {
		return v.error(field+".use", "tlc-main needs a Quint model")
	}
	if in.text("depth") != "deep" {
		return v.error(field+".depth", "a family needs deep")
	}
	if shards, err := number(in, "shards").Int64(); err != nil || shards < 1 || int64(int(shards)) != shards {
		return v.error(field+".shards", "expected a positive integer")
	}
	if !relative(in.get("path")) {
		return v.error(field+".path", "expected a relative path without ..")
	}
	if strings.Count(in.text("path"), ShardToken) != 1 {
		return v.error(field+".path", "expected exactly one {shard}")
	}
	if duration(in.get("timeout")) <= 0 {
		return v.error(field+".timeout", "expected a positive Go duration")
	}
	if !in.has("generate") {
		return nil
	}
	args, err := v.array(in, "generate", field+".generate")
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return v.error(field+".generate", "expected a non-empty array of strings")
	}
	shardTokens := 0
	for i, arg := range args {
		text, ok := arg.(string)
		if !ok || strings.ContainsRune(text, 0) {
			return v.error(fmt.Sprintf("%s.generate[%d]", field, i), "expected a string without NUL")
		}
		shardTokens += strings.Count(text, ShardToken)
	}
	program := args[0].(string)
	if strings.Contains(program, ShardToken) {
		return v.error(field+".generate[0]", "{shard} is not allowed in the generator program")
	}
	if shardTokens != 1 {
		return v.error(field+".generate", "expected exactly one {shard} in the generator arguments")
	}
	if program == "quint" {
		if !quintGeneratorPinned() {
			return v.error(field+".generate[0]", "QUINT_ROW does not name a declared Quint pin; run the Bazel formal-model target")
		}
		return nil
	}
	if GeneratorIsTool(v.root, program) {
		v.recordPath(filepath.Join(v.root, generatorPins[program].path))
		return nil
	}
	if _, err := v.path(program, field+".generate[0]", "", "file"); err == nil {
		return nil
	}
	return v.error(field+".generate[0]", "expected a regular repository file or a pinned tool (bun, go or quint)")
}

type generatorPin struct {
	path    string
	pattern *regexp.Regexp
}

var generatorPins = map[string]generatorPin{
	"bun": {".bun-version", regexp.MustCompile(`^\s*[0-9]+\.[0-9]+\.[0-9]+\S*\s*$`)},
	"go":  {"tools/go.mod", regexp.MustCompile(`(?m)^go[ \t]+[0-9]+\.[0-9]+(?:\.[0-9]+)?[ \t]*$`)},
}

func (p generatorPin) valid(root string) bool {
	data, err := ReadSource(filepath.Join(root, p.path))
	return err == nil && p.pattern.Match(data)
}

var quintRowPattern = regexp.MustCompile(`^quint(-aarch64)?[ \t]+[0-9]+\.[0-9]+\.[0-9]+[ \t]+[a-f0-9]{64}[ \t\n\r]*$`)

func quintGeneratorPinned() bool {
	row, err := ReadSource(os.Getenv("QUINT_ROW"))
	return err == nil && quintRowPattern.Match(row)
}

// GeneratorIsTool matches the validator's precedence when a repository file has a tool's name.
func GeneratorIsTool(root, program string) bool {
	if program == "quint" {
		return quintGeneratorPinned()
	}
	pin := generatorPins[program]
	return pin.path != "" && pin.valid(root)
}

// RelativePath reports whether a token can name a file relative to the scratch root.
func RelativePath(path string) bool { return relative(path) }

// CheckShardModule checks that the file declares the module and the holds passed to TLC.
func CheckShardModule(path, module string, holds []Property) error {
	source, err := ReadSource(path)
	if err != nil {
		return err
	}
	defs := quintDefinitions(source, module)
	if defs == nil {
		return fmt.Errorf("%s is not declared in %s", module, filepath.Base(path))
	}
	var missing []string
	for _, hold := range holds {
		if defs[hold.Name] == "" || defs[hold.Name] == "temporal" {
			missing = append(missing, hold.Name)
		}
	}
	if len(missing) != 0 {
		return fmt.Errorf("shard module %s is missing hold definitions: %s", module, strings.Join(missing, ", "))
	}
	return nil
}
