//go:build !testhooks

package main

type ciLaneHooks struct{}

func (ciLaneHooks) runBeforePublish() {}
