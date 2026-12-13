package dispatchtest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/dispatchblocks"
)

// VersionFixtureDir is where the version answers Dispatch gave for the markdown the daemon's tests
// read are kept, from any package directly under internal/: one file for each markdown, named by
// the first 16 hex of its SHA-256 (VersionFixtureName). Dispatch's own test
// (TestTheVersionTreeFixturesAreThisBuildsAnswers in packages/envoy/internal/dispatch/api) holds
// each to this build's answer and, under -update, writes it.
var VersionFixtureDir = filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-version-trees")

// recordFixtures has a test record each markdown it reads that no file holds yet: the file is
// written with the markdown alone, for Dispatch's test to answer under -update. It is a flag of
// the test binary rather than a variable of the environment, which each package's TestMain guard
// strips of every LEGION_* name.
var recordFixtures = flag.Bool("record-version-fixtures", false, "write a version fixture holding the markdown alone for each markdown a test reads that no fixture answers")

// VersionFixture is one version answer Dispatch gave beside the markdown it read.
type VersionFixture struct {
	Markdown     string                  `json:"markdown"`
	MarkdownTree json.RawMessage         `json:"markdown_tree,omitempty"`
	TypedBlocks  *[]dispatchblocks.Block `json:"typed_blocks,omitempty"`
}

// VersionFixtureName is the file name of markdown's version answer.
func VersionFixtureName(markdown string) string {
	sum := sha256.Sum256([]byte(markdown))
	return hex.EncodeToString(sum[:8]) + ".json"
}

// RecordedBlocks is the typed blocks Dispatch answered for a version holding markdown, read from
// its fixture as the daemon's client reads the answer (dispatchblocks.Read), so a stand-in of
// dispatch.Client answers a version as Dispatch does without reading markdown itself. A markdown
// no file answers is an error naming how to record it.
func RecordedBlocks(markdown string) ([]dispatchblocks.Block, error) {
	fixture, err := RecordedVersion(markdown)
	if err != nil {
		return nil, err
	}
	return dispatchblocks.Read(fixture.MarkdownTree, fixture.TypedBlocks)
}

// RecordedVersion is the whole version answer Dispatch gave for markdown, for a stand-in that
// serves Dispatch's HTTP route rather than dispatch.Client. A markdown no file answers is an
// error naming how to record it.
func RecordedVersion(markdown string) (VersionFixture, error) {
	path := filepath.Join(VersionFixtureDir, VersionFixtureName(markdown))
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if *recordFixtures {
			stub, _ := json.MarshalIndent(VersionFixture{Markdown: markdown}, "", "  ")
			if err := os.WriteFile(path, append(stub, '\n'), 0o644); err != nil {
				return VersionFixture{}, fmt.Errorf("record %s: %w", path, err)
			}
		}
		return VersionFixture{}, fmt.Errorf("no version answer of Dispatch is recorded for %q in %s: run the test with -record-version-fixtures, then Dispatch's TestTheVersionTreeFixturesAreThisBuildsAnswers with -update", markdown, path)
	}
	if err != nil {
		return VersionFixture{}, err
	}
	var fixture VersionFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		return VersionFixture{}, fmt.Errorf("decode %s: %w", path, err)
	}
	if fixture.Markdown != markdown {
		return VersionFixture{}, fmt.Errorf("%s holds the answer for another markdown", path)
	}
	return fixture, nil
}

// RecordedVersionInProject binds a recorded project to the test's own project. Only the fixture
// uses the fixed key: the answer's Markdown, tree and reference facts keep the test's real issue
// keys, so a random project does not require another copy of the same parser answer.
func RecordedVersionInProject(markdown, project string) (VersionFixture, error) {
	const fixtureProject = "FIXTURE"
	prefix := "dispatch://" + project + "-"
	if !strings.Contains(markdown, prefix) {
		return RecordedVersion(markdown)
	}
	template := strings.ReplaceAll(markdown, prefix, "dispatch://"+fixtureProject+"-")
	fixture, err := RecordedVersion(template)
	if err != nil {
		return VersionFixture{}, err
	}
	encoded, err := json.Marshal(fixture)
	if err != nil {
		return VersionFixture{}, err
	}
	bound := strings.ReplaceAll(string(encoded), fixtureProject+"-", project+"-")
	if err := json.Unmarshal([]byte(bound), &fixture); err != nil {
		return VersionFixture{}, err
	}
	if fixture.Markdown != markdown {
		return VersionFixture{}, fmt.Errorf("binding the version fixture to project %s changed its Markdown", project)
	}
	return fixture, nil
}
