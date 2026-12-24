//go:build !linux

package main

type rssWatch struct{}

func watchRSS() *rssWatch { return &rssWatch{} }

func (*rssWatch) peak() (int64, bool) { return 0, false }
