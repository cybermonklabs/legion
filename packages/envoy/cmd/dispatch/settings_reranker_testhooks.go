//go:build testhooks

package main

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rerank"

func testReranker() rerank.Reranker { return rerank.Reverse{} }
