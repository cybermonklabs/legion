//go:build basebuild

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

var deniedSupportPinSeedOrigins = text.NewOrigins("https://dispatch.example")

type deniedSupportPinEvidenceFile struct {
	Report      apitest.DeniedSupportPinFourArmReport `json:"report"`
	BaseFull    apitest.DeniedSupportPinArm           `json:"base_full"`
	BaseVisible apitest.DeniedSupportPinArm           `json:"base_visible"`
	HeadFull    apitest.DeniedSupportPinArm           `json:"head_full"`
	HeadVisible apitest.DeniedSupportPinArm           `json:"head_visible"`
}

func TestReferencedByDeniedSupportPinsAcrossNamedBuilds(t *testing.T) {
	if strings.TrimSpace(os.Getenv(evidenceVariable)) == "" {
		couldNotRun(t, "EVIDENCE_DIR is unset: name a directory outside the checkout for the denied-support pin evidence")
	}
	builds := prepareNamedBuilds(t)
	baseInfo := builds.build(t, baselineBuild)
	headInfo := builds.build(t, headBuild)

	readFrom := func(proc *dispatchProcess) apitest.DeniedSupportPinHTTPFunc {
		return func(method, path, login string) (int, http.Header, []byte) {
			t.Helper()
			header := asUser(login)
			header.Set("Dispatch-Trees", "1")
			answer := proc.send(t, method, path, "", header)
			return answer.status, answer.header, answer.body
		}
	}

	runDatabase := func(visible bool) (
		map[string]apitest.DeniedSupportPinSeed,
		map[string]apitest.DeniedSupportPinArm,
		map[string]apitest.DeniedSupportPinArm,
	) {
		t.Helper()
		ctx := testwait.Context(t)
		databaseURL := storetest.Empty(t)
		options := dispatchOptions{}

		baseProc := builds.start(t, baselineBuild, databaseURL, options)

		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			t.Fatalf("open database for seeding (visible=%t): %v", visible, err)
		}
		seeds := apitest.SeedAllDeniedSupportPinWorlds(t, database.Pool, deniedSupportPinSeedOrigins, visible)
		database.Pool.Close()

		baseArms := make(map[string]apitest.DeniedSupportPinArm, len(apitest.DeniedSupportPinWorlds))
		for _, world := range apitest.DeniedSupportPinWorlds {
			baseArms[world.Name()] = apitest.ReadDeniedSupportPinArm(t, apitest.DeniedSupportPinArmOptions{
				Source:       "named_builds_baseline",
				Commit:       baseInfo.Commit,
				World:        world,
				Visible:      visible,
				IsHead:       false,
				RequestShape: apitest.DeniedSupportPinRequestShape,
			}, readFrom(baseProc))
		}
		stop(t, baseProc)
		releaseProcessExit(t, baseProc.Process, 0)

		headProc := builds.start(t, headBuild, databaseURL, options)
		headArms := make(map[string]apitest.DeniedSupportPinArm, len(apitest.DeniedSupportPinWorlds))
		for _, world := range apitest.DeniedSupportPinWorlds {
			headArms[world.Name()] = apitest.ReadDeniedSupportPinArm(t, apitest.DeniedSupportPinArmOptions{
				Source:       "named_builds_head",
				Commit:       headInfo.Commit,
				World:        world,
				Visible:      visible,
				IsHead:       true,
				RequestShape: apitest.DeniedSupportPinRequestShape,
			}, readFrom(headProc))
		}

		checkDB, err := store.Open(ctx, databaseURL)
		if err != nil {
			t.Fatalf("reopen database after head reads (visible=%t): %v", visible, err)
		}
		for _, world := range apitest.DeniedSupportPinWorlds {
			after := apitest.VerifyDeniedSupportPinSeedFacts(t, checkDB.Pool, world, visible)
			if !reflect.DeepEqual(after, seeds[world.Name()].Facts) {
				t.Errorf("%s (visible=%t): seed facts changed after head migration/reads:\nbefore: %+v\nafter:  %+v",
					world.Name(), visible, seeds[world.Name()].Facts, after)
			}
		}
		checkDB.Pool.Close()

		stop(t, headProc)
		releaseProcessExit(t, headProc.Process, 0)
		return seeds, baseArms, headArms
	}

	fullSeeds, baseFull, headFull := runDatabase(false)
	visibleSeeds, baseVisible, headVisible := runDatabase(true)

	for _, world := range apitest.DeniedSupportPinWorlds {
		t.Run(world.Name(), func(t *testing.T) {
			name := world.Name()
			report := apitest.VerifyDeniedSupportPinFourArms(
				t,
				world,
				fullSeeds[name].Facts,
				visibleSeeds[name].Facts,
				baseFull[name],
				baseVisible[name],
				headFull[name],
				headVisible[name],
			)
			report.BaselineBinarySHA256 = baseInfo.BinarySHA256
			report.HeadBinarySHA256 = headInfo.BinarySHA256

			encoded, err := json.MarshalIndent(deniedSupportPinEvidenceFile{
				Report:      report,
				BaseFull:    baseFull[name],
				BaseVisible: baseVisible[name],
				HeadFull:    headFull[name],
				HeadVisible: headVisible[name],
			}, "", "  ")
			if err != nil {
				t.Fatalf("encode pin evidence for %s: %v", name, err)
			}
			evidencePath := filepath.Join(builds.evidence, "pin-evidence-"+name+".json")
			if err := os.WriteFile(evidencePath, append(encoded, '\n'), 0o644); err != nil {
				t.Fatalf("write pin evidence %s: %v", evidencePath, err)
			}
		})
	}
}
