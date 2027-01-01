//go:build testhooks

package apitest

import (
	"encoding/json"
	"path/filepath"
	"reflect"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var VersionBlocksFixtures = filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "dispatch-version-blocks")

func blocksBesideTheirTokens(blocks []model.ArtifactBlock) []model.ArtifactBlock {
	stripped := make([]model.ArtifactBlock, len(blocks))
	for index, block := range blocks {
		block.Token = ""
		stripped[index] = block
	}
	return stripped
}

func SameVersionRead(fixture, answer []byte) bool {
	var held, served VersionBlocksAnswer
	if json.Unmarshal(fixture, &held) != nil || json.Unmarshal(answer, &served) != nil || held.Blocks == nil || served.Blocks == nil {
		return false
	}
	return held.Markdown == served.Markdown && reflect.DeepEqual(blocksBesideTheirTokens(*held.Blocks), blocksBesideTheirTokens(*served.Blocks))
}
