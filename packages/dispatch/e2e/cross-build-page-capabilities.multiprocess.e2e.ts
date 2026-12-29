/** @stack real Dispatch serves pinned previous-release pages to a mixed Dispatch fleet. */
import {
  currentPageCompatibility,
  f0PageCompatibility,
  v44PageCompatibility,
  wrongPageClass,
} from "./cross-build-page-capabilities";
import { resetCrossBuild } from "./cross-build-test-helpers";
import { test } from "./test";

test.use({ actionTimeout: 15_000, navigationTimeout: 15_000 });

test.beforeEach(resetCrossBuild);

// SLOW(>=2s): Chromium verifies the shipped entry and opens the v44 page against both servers.
test("safe delete: page capability: v44.1.0", v44PageCompatibility);

// SLOW(>=2s): Chromium verifies the shipped entry and opens the F0 page against both servers.
test("safe delete: page capability: F0", f0PageCompatibility);

// SLOW(>=2s): Chromium verifies the shipped entry and opens the release page against both servers.
test("safe delete: page capability: current", currentPageCompatibility);

// SLOW(>=2s): Chromium opens the current release page before applying the earlier-page precondition.
test("safe delete: page capability: wrong-class control", wrongPageClass);
