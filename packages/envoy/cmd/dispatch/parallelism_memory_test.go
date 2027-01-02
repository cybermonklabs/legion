//go:build memory && testhooks

package main

func init() { dispatchTestParallelism = 0 }
