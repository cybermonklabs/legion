package ghroutetest

import "strings"

const PinnedCheckPortSHA256 = "c9de67d5912999d7f7aa144a3c56c87761fa28a67d2c9a731d32f1f395da6bb4"

func PinnedCheckReads(argv []string) bool {
	first := ""
	if len(argv) > 0 {
		first = argv[0]
	}
	switch {
	case first == "--help" || first == "-h" || first == "--version":
		return true
	case strings.HasPrefix(first, "-"):
		var words []string
		skip := false
		for _, word := range argv {
			if !skip && (word == "-R" || word == "--repo") {
				skip = true
				continue
			}
			if skip || strings.HasPrefix(word, "-") {
				skip = false
				continue
			}
			words = append(words, word)
		}
		return pinnedIsRead(words)
	case first == "api":
		return pinnedAPIRead(argv[1:])
	}
	return pinnedIsRead(argv)
}

var (
	pinnedReadAll = wordSet("auth browse completion config alias extension help licenses search status version --help -h --version")
	pinnedReadTwo = wordSet("pr:view pr:list issue:view issue:list run:view run:list repo:view repo:list " +
		"release:view release:list workflow:view workflow:list project:view project:list ruleset:view ruleset:list " +
		"release:download pr:status issue:status pr:checks pr:diff pr:checkout run:watch run:download repo:clone " +
		"repo:set-default ruleset:check variable:get cache:list label:list org:list gpg-key:list ssh-key:list " +
		"codespace:list variable:list attestation:verify attestation:download")
)

func pinnedIsRead(words []string) bool {
	first, second := "", ""
	if len(words) > 0 {
		first = words[0]
	}
	if len(words) > 1 {
		second = words[1]
	}
	return first == "" || pinnedReadAll[first] || pinnedReadTwo[first+":"+second]
}

var (
	pinnedAPIValueOptions = wordSet("--method --field --raw-field --header --jq --template --preview --cache --input --hostname")
	pinnedFieldOptions    = wordSet("-f -F --field --raw-field")
)

func pinnedAPIRead(args []string) bool {
	var endpoint, method, host, input, pending string
	field := false
	for _, word := range args {
		option, value := "", ""
		switch {
		case pending != "":
			option, value, pending = pending, word, ""
		case strings.HasPrefix(word, "--") && strings.Contains(word, "="):
			option, value, _ = strings.Cut(word, "=")
		case pinnedAPIValueOptions[word]:
			option = word
		case len(word) > 1 && word[0] == '-' && word[1] != '-':
			if at := strings.IndexAny(word[1:], "XfFHpqt"); at >= 0 {
				option, value = "-"+word[1+at:2+at], strings.TrimPrefix(word[2+at:], "=")
			}
		}
		if option != "" && value == "" && !strings.HasSuffix(word, "=") {
			pending, option = option, ""
			if pinnedFieldOptions[pending] {
				field = true
			}
		}
		if !strings.HasPrefix(word, "-") && option == "" && pending == "" && endpoint == "" {
			endpoint = word
		}
		switch {
		case option == "-X" || option == "--method":
			method = strings.ToUpper(value)
		case option == "--hostname":
			host = value
		case option == "--input":
			input = value
		case pinnedFieldOptions[option]:
			field = true
		}
	}
	if host == "" {
		host = "github.com"
	}
	if len(host) != len("github.com") || !strings.EqualFold(host, "github.com") || strings.Contains(endpoint, "://") {
		return false
	}
	path := strings.TrimLeft(endpoint, "/")
	if end := strings.IndexAny(path, "?#"); end >= 0 {
		path = path[:end]
	}
	if path == "graphql" || input != "" {
		return false
	}
	if method != "" {
		return method == "0" || method == "GET" || method == "HEAD"
	}
	return !field
}

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}
