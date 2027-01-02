//go:build testhooks

package main

import "github.com/sjawhar/envoy/internal/dispatch/rerank"

func init() {
	rerankerKinds["reverse"] = func(env settingValues, problems *settingProblems) rerank.Reranker {
		refuseUnreadByReranker(env, problems, rerankerEndpointSetting, rerankerDeploymentSetting)
		return rerank.Reverse{}
	}
}
