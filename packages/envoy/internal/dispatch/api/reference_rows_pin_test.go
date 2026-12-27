package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func runDeniedSupportPinHeadTest(t *testing.T, shape apitest.DeniedSupportPinShape, denial apitest.DeniedSupportKind) {
	t.Helper()
	t.Parallel()
	world := apitest.DeniedSupportPinWorldNamed(shape, denial)

	fullHandler, fullDB, fullDeps := newTestServer(t, testServerOptions{settle: time.Hour})
	visibleHandler, visibleDB, visibleDeps := newTestServer(t, testServerOptions{settle: time.Hour})

	fullSeed := apitest.SeedDeniedSupportPinWorld(t, fullDB.Pool, fullDeps.Origins, world, false)
	visibleSeed := apitest.SeedDeniedSupportPinWorld(t, visibleDB.Pool, visibleDeps.Origins, world, true)

	readFrom := func(handler http.Handler) apitest.DeniedSupportPinHTTPFunc {
		return func(method, path, login string) (int, http.Header, []byte) {
			t.Helper()
			if method != http.MethodGet {
				t.Fatalf("unexpected HTTP method %s for %s", method, path)
			}
			response := listRead(t, handler, path, listReadOptions{login: login, trees: true})
			return response.Code, response.Header().Clone(), response.Body.Bytes()
		}
	}

	headFull := apitest.ReadDeniedSupportPinArm(t, apitest.DeniedSupportPinArmOptions{
		Source:       "in_process_api",
		World:        world,
		Visible:      false,
		IsHead:       true,
		RequestShape: apitest.DeniedSupportPinRequestShape,
	}, readFrom(fullHandler))
	headVisible := apitest.ReadDeniedSupportPinArm(t, apitest.DeniedSupportPinArmOptions{
		Source:       "in_process_api",
		World:        world,
		Visible:      true,
		IsHead:       true,
		RequestShape: apitest.DeniedSupportPinRequestShape,
	}, readFrom(visibleHandler))

	apitest.VerifyDeniedSupportPinHeadArms(t, world, fullSeed.Facts, visibleSeed.Facts, headFull, headVisible)
}

func TestReferencedByDeniedSupportLostPinNoRemovalProjectDenied(t *testing.T) {
	runDeniedSupportPinHeadTest(t, apitest.DeniedSupportPinShapeLostPinNoRemoval, apitest.DeniedSupportProjectDenied)
}

func TestReferencedByDeniedSupportLostPinNoRemovalAuthorReserved(t *testing.T) {
	runDeniedSupportPinHeadTest(t, apitest.DeniedSupportPinShapeLostPinNoRemoval, apitest.DeniedSupportAuthorReserved)
}

func TestReferencedByDeniedSupportLostPinNoIndexedBelowProjectDenied(t *testing.T) {
	runDeniedSupportPinHeadTest(t, apitest.DeniedSupportPinShapeLostPinNoIndexedBelow, apitest.DeniedSupportProjectDenied)
}

func TestReferencedByDeniedSupportLostPinNoIndexedBelowAuthorReserved(t *testing.T) {
	runDeniedSupportPinHeadTest(t, apitest.DeniedSupportPinShapeLostPinNoIndexedBelow, apitest.DeniedSupportAuthorReserved)
}

func TestReferencedByDeniedSupportReplacedVersionProjectDenied(t *testing.T) {
	runDeniedSupportPinHeadTest(t, apitest.DeniedSupportPinShapeReplacedVersion, apitest.DeniedSupportProjectDenied)
}

func TestReferencedByDeniedSupportReplacedVersionAuthorReserved(t *testing.T) {
	runDeniedSupportPinHeadTest(t, apitest.DeniedSupportPinShapeReplacedVersion, apitest.DeniedSupportAuthorReserved)
}

func TestReferencedByDeniedSupportAddedPinProjectDenied(t *testing.T) {
	runDeniedSupportPinHeadTest(t, apitest.DeniedSupportPinShapeAddedPin, apitest.DeniedSupportProjectDenied)
}

func TestReferencedByDeniedSupportAddedPinAuthorReserved(t *testing.T) {
	runDeniedSupportPinHeadTest(t, apitest.DeniedSupportPinShapeAddedPin, apitest.DeniedSupportAuthorReserved)
}
