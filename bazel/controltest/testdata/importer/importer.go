package importer

import (
	"github.com/sjawhar/legion/bazel/controltest/embedded"
	"github.com/sjawhar/legion/bazel/controltest/relay"
	"github.com/sjawhar/legion/bazel/controltest/unrelated"
	"github.com/sjawhar/legion/bazel/controltest/written"
)

func answer() int {
	return relay.Answer() + unrelated.Zero() + embedded.Zero() + written.Zero()
}
