// Package containerlog writes what a container logs to a file as it comes, for the image helper
// commands (internal/testnats/cmd/natsimage, internal/eventstoreimage), whose starts hand their
// containers' output to the file a start names (containerhelper's Starter). It links
// testcontainers-go, which containerhelper does not, so only those commands import it.
package containerlog

import (
	"os"
	"sync"

	"github.com/testcontainers/testcontainers-go"
)

// To is a testcontainers log consumer that appends each line a container logs to file.
func To(file *os.File) testcontainers.LogConsumer { return &consumer{file: file} }

type consumer struct {
	mu   sync.Mutex
	file *os.File
}

func (c *consumer) Accept(line testcontainers.Log) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, _ = c.file.Write(line.Content)
}
