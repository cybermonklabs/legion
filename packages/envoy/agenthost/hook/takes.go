package hook

import "errors"

func takenMessages(run *Run, session string, candidates []string) (map[string]bool, error) {
	if _, ok := run.PluginDataDirectory(run.Host); !ok {
		return nil, errors.New("the plugin's state directory is unset")
	}
	return nil, errors.New("the take read is not ported yet")
}
