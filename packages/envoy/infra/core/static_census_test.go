package core_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/staticcensus"
)

// The static user census refuses each key it does not know, so it must read each auth.conf this
// package renders, every user under its name: the goldens, each layout step of a hub with a
// websocket listener, and the file a private hub's start script writes. The break it catches is a
// key or a form that the render gains and the census lacks.
func TestTheStaticUserCensusReadsEachRenderedAuthConf(t *testing.T) {
	t.Parallel()
	texts := map[string]string{}
	paths, err := filepath.Glob("testdata/authorization-*.golden")
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	for _, path := range paths {
		texts[filepath.Base(path)] = golden(t, filepath.Base(path))
	}
	for _, step := range layoutSteps {
		hub := stepRenderInput(t, step)
		hub.StaticUsersTCPOnly = true
		texts["websocket-"+string(step)] = renderedStep(t, hub)
	}
	script, err := privateOnly().StartScript(nil, nil, "/tmp/nats.conf")
	require.NoError(t, err)
	_, quoted, _ := strings.Cut(script, "printf '%s' '")
	texts["private-start-script"], _, _ = strings.Cut(quoted, "' > ")
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rendered, err := core.ConfUsers([]byte(text))
			require.NoError(t, err)
			var want []string
			for _, user := range rendered {
				want = append(want, "static:"+user.Name)
			}
			users, err := staticcensus.ReadStaticUsers(text)
			require.NoError(t, err)
			publishers, _ := users.Judge(staticcensus.Family{Capture: ">"}, ">")
			require.Equal(t, want, publishers, "each rendered user publishes somewhere, under its name")
		})
	}
}
