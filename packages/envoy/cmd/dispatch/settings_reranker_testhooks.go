//go:build testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/rerank"

func testReranker() rerank.Reranker { return rerank.Reverse{} }
