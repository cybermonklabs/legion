package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/mergestate"
)

// The R9T rig builds the merge-state adapters the way mergeStateLoop does at this commit.

func r9tMergeStates(client *githubapp.Client) mergestate.GitHub { return newAppMergeStates(client) }

func r9tCatalog(client *githubapp.Client) mergestate.RepositoryCatalog {
	return appRepositoryCatalog{client}
}
