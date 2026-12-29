// Command other flushes outside the Dispatch server's tree.
package main

// writer flushes with no FlushError outside internal/dispatch.
type writer struct{}

func (writer) Flush() {} // allowed: outside internal/dispatch

func main() {}
