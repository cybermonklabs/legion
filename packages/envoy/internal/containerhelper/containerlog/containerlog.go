package containerlog

import (
	"os"
	"sync"

	"github.com/testcontainers/testcontainers-go"
)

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
