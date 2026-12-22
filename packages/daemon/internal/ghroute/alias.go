package ghroute

import "strings"

// ConfiguredAlias finds a configured alias that gh registered for argv. The keys
// in aliases are the tokenized names joined by a space. Ask only for help of
// the root and its built-in groups, never of the alias itself: even --help can
// run a shell alias. The ALIAS COMMANDS in a parent's help exclude names that
// gh ignored because they collide with a built-in command or extension.
func ConfiguredAlias(argv []string, aliases map[string]string, help func([]string) (string, error)) (name string, value string, args []string, err error) {
	walk := ghWalk{help: help}
	var leading []string
	for i := 0; i < len(argv); i++ {
		word := argv[i]
		switch {
		case word == "-R" || word == "--repo":
			if i+1 == len(argv) {
				return "", "", nil, nil
			}
			leading = append(leading, word, argv[i+1])
			i++
		case strings.HasPrefix(word, "--repo="), strings.HasPrefix(word, "-R"), word == "--help", strings.HasPrefix(word, "--help="):
			leading = append(leading, word)
		case strings.HasPrefix(word, "-"), len(walk.path) == 0 && word == "help":
			return "", "", nil, nil
		default:
			name := word
			if len(walk.path) != 0 {
				name = strings.Join(walk.path, " ") + " " + word
			}
			value, configured := aliases[name]
			nested := false
			for key := range aliases {
				if len(key) > len(name) && key[len(name)] == ' ' && strings.HasPrefix(key, name) {
					nested = true
					break
				}
			}
			if !configured && !nested {
				return "", "", nil, nil
			}
			if walk.parent == nil {
				root, err := readGhCommand(nil, "`gh`", help)
				if err != nil {
					return "", "", nil, err
				}
				walk.parent = &root
			}
			if walk.parent.ghAliases[word] {
				if configured {
					tail := argv[i+1:]
					if len(leading) != 0 {
						tail = append(leading, tail...)
					}
					return name, value, tail, nil
				}
				return "", "", nil, nil
			}
			if !nested || !walk.parent.listed[word] || walk.check(word) != nil {
				return "", "", nil, nil
			}
			cmd, err := walk.read(word)
			if err != nil || !cmd.group || cmd.runs {
				return "", "", nil, err
			}
		}
	}
	return "", "", nil, nil
}
