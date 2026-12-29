package daemon

import (
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
)

const consumerNamesLine = "daemon: the durable consumers' naming"

func logConsumerNames(log *slog.Logger, mode consumernames.Mode) {
	if mode == "" {
		mode = consumernames.ModeFixed
	}
	log.Info(consumerNamesLine, "consumer_names", string(mode))
}
