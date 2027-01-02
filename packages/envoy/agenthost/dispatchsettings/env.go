package dispatchsettings

import (
	"os"
	"os/user"
	"sort"
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func (e Env) lookup(name string) (string, bool) {
	if e.Lookup == nil {
		return os.LookupEnv(name)
	}
	return e.Lookup(name)
}

func (e Env) get(name string) string {
	value, _ := e.lookup(name)
	return value
}

func (e Env) nonEmpty(name string) (string, bool) {
	value, ok := e.lookup(name)
	return value, ok && value != ""
}

func (e Env) trimmed(name string) string { return hookkit.TrimJS(e.get(name)) }

func (e Env) environ() []string {
	if e.Environ == nil {
		return os.Environ()
	}
	return e.Environ()
}

func (e Env) with(overrides map[string]*string) Env {
	if len(overrides) == 0 {
		return e
	}
	inner := e
	return Env{
		Lookup: func(name string) (string, bool) {
			if value, ok := overrides[name]; ok {
				if value == nil {
					return "", false
				}
				return *value, true
			}
			return inner.lookup(name)
		},
		Environ: func() []string {
			seen := map[string]bool{}
			out := []string{}
			for _, entry := range inner.environ() {
				name, _, _ := strings.Cut(entry, "=")
				if _, over := overrides[name]; over {
					continue
				}
				seen[name] = true
				out = append(out, entry)
			}
			names := make([]string, 0, len(overrides))
			for name := range overrides {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				if value := overrides[name]; value != nil {
					out = append(out, name+"="+*value)
				}
			}
			return out
		},
	}
}

// With is the environment with values set over it, as {...env, ...values} is in the plugins.
func (e Env) With(values map[string]string) Env {
	overrides := make(map[string]*string, len(values))
	for name, value := range values {
		overrides[name] = &value
	}
	return e.with(overrides)
}

// HomeDirectory is os.homedir() in Bun: a non-empty HOME, else the account's home directory.
func HomeDirectory(e Env) string {
	if home, ok := e.nonEmpty("HOME"); ok {
		return home
	}
	if account, err := user.Current(); err == nil {
		return account.HomeDir
	}
	return ""
}
