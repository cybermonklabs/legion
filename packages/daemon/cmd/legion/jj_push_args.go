package main

import (
	"iter"
	"slices"
	"strings"
)

type jjPush struct {
	args        []string
	push        bool
	leave       bool
	options     []string
	repository  bool
	end         int
	configEnd   int
	pushOnly    map[int]bool
	noSnapshot  bool
	quiet       bool
	revisions   []jjRevision
	lattice     bool
	branch      string
	lease       string
	revisionArg string
	unreadable  bool
	help        bool
	atOperation bool
}

func (p jjPush) revision(i int) (prefix, argument string) {
	r := p.revisions[i]
	return p.args[r.index][:r.offset], p.args[r.index][r.offset:]
}

func (p jjPush) revisionWords(i int, words []string) iter.Seq[string] {
	r := p.revisions[i]
	return func(yield func(string) bool) {
		for k, word := range words {
			if k > 0 && r.offset == 0 && !yield(p.args[r.index-1]) {
				return
			}
			if !yield(word) {
				return
			}
		}
	}
}

type jjRevision struct{ index, offset int }

var jjGlobalValues = slices.Concat(jjWordValues, []string{"--config-toml"})

var jjPushValues = slices.Concat(jjGlobalValues, []string{"--remote", "-b", "--bookmark", "-t", "--tag", "-r", "--revision", "--revisions", "-c", "--change", "--named", "-o", "--option", "--branch", "--expect-git-head"})

type jjOccurrence struct {
	name               string
	level, first, last int
}

func readJJPush(args []string) jjPush {
	p := jjPush{args: args, pushOnly: map[int]bool{}, end: len(args)}
	var pair []string
	var pairAt [2]int
	var occurrences []jjOccurrence
	configLevel := -1
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			p.unreadable = p.unreadable || i+1 != len(args)
			p.end = i
			break
		}
		values := jjGlobalValues
		if len(pair) == 2 {
			values = jjPushValues
		}
		name, offset, option := jjOption(arg, values)
		if !option {
			switch {
			case jjHelpWord(arg):
				p.leave, p.help = true, true
			case arg == "--dry-run":
				p.leave, p.unreadable = true, true
			case arg == "--debug" || arg == "--no-integrate-operation" || arg == "--ignore-immutable":
				p.pushOnly[i] = true
			case arg == "--quiet":
				p.pushOnly[i], p.quiet = true, true
			case arg == "--ignore-working-copy":
				p.pushOnly[i], p.noSnapshot = true, true
			case arg == "--no-pager":
			default:
				if !strings.HasPrefix(arg, "-") && len(pair) < 2 {
					pairAt[len(pair)] = i
					pair = append(pair, arg)
				} else {
					p.unreadable = true
				}
			}
			continue
		}
		first, at := i, i
		if offset < 0 {
			if i+1 == len(args) {
				p.unreadable = true
				break
			}
			i++
			at, offset = i, 0
		}
		switch name {
		case "-R", "--repository", "--config", "--config-file", "--config-toml":
			occurrences = append(occurrences, jjOccurrence{name: name, level: len(pair), first: first, last: at})
			switch name {
			case "-R", "--repository":
				p.repository = true
			case "--config":
				configLevel = len(pair)
			}
		case "--at-operation", "--at-op":
			p.leave, p.atOperation = true, true
		case "--color":
			for j := first; j <= at; j++ {
				p.pushOnly[j] = true
			}
		case "-r", "--revision":
			p.unreadable = p.unreadable || p.revisionArg != ""
			p.revisionArg = args[at][offset:]
			p.revisions = append(p.revisions, jjRevision{index: at, offset: offset})
		case "--branch":
			p.unreadable = p.unreadable || p.branch != ""
			p.branch = args[at][offset:]
		case "--expect-git-head":
			p.unreadable = p.unreadable || p.lease != ""
			p.lease = args[at][offset:]
		case "-c", "--change", "--revisions":
			p.unreadable = true
			p.revisions = append(p.revisions, jjRevision{index: at, offset: offset})
		case "--named":
			p.unreadable = true
			if eq := strings.IndexByte(args[at][offset:], '='); eq >= 0 {
				p.revisions = append(p.revisions, jjRevision{index: at, offset: offset + eq + 1})
			}
		default:
			p.unreadable = true
		}
	}
	for k, o := range occurrences {
		deeper := func(later jjOccurrence) bool { return later.name == o.name && later.level > o.level }
		if o.name == "-R" || o.name == "--repository" || !slices.ContainsFunc(occurrences[k+1:], deeper) {
			p.options = append(p.options, args[o.first:o.last+1]...)
		}
	}
	p.configEnd = p.end
	if configLevel == 0 || configLevel == 1 {
		p.configEnd = pairAt[configLevel]
	}
	p.push = len(pair) == 2 && pair[0] == "git" && pair[1] == "push"
	p.lattice = len(pair) == 2 && pair[0] == "lattice" && pair[1] == "publish"
	return p
}

func jjOption(arg string, values []string) (name string, offset int, ok bool) {
	for _, value := range values {
		switch {
		case arg == value:
			return value, -1, true
		case strings.HasPrefix(value, "--"):
			if strings.HasPrefix(arg, value+"=") {
				return value, len(value) + 1, true
			}
		case strings.HasPrefix(arg, value):
			if arg[len(value)] == '=' {
				return value, len(value) + 1, true
			}
			return value, len(value), true
		}
	}
	return "", 0, false
}

func (p jjPush) steps() bool { return p.push && !p.leave }
