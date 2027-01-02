//go:build testhooks

package main

import "github.com/cybermonklabs/legion/dispatch/internal/rerank"

func testReranker() rerank.Reranker { return rerank.Reverse{} }
