/** @stack real document delete, restore, and retained rows across Dispatch builds. */
import {
  alreadyOpenEditor,
  countZeroEditor,
  deletedReturningTab,
  deleteFlagModes,
  otherCallers,
  restoredReturningTab,
  unknownEventType,
} from "./cross-build-delete-flag";
import { capableInput, earlierInput, staleEarlierReconnect } from "./cross-build-earlier-page";
import { threeTexts } from "./cross-build-three-texts";
import { rollback, rollbackPages, rollbackS1Merge } from "./cross-build-delete-rollback";
import { smokeCliDeleteRestore, smokePageDeleteRestore } from "./cross-build-delete-smoke";
import { builds, resetCrossBuild } from "./cross-build-test-helpers";
import { test } from "./test";

test.describe.configure({ timeout: 24_000 });
test.use({ actionTimeout: 15_000, navigationTimeout: 15_000 });

test.beforeEach(resetCrossBuild);

// SLOW(>=2s): two projects and real delete and restore requests at each flag setting.
test(
  "safe delete: flag and capability: flag: off refuses both operations, project limits them, and on permits both projects",
  deleteFlagModes
);

// SLOW(>=2s): an open earlier editor crosses a flag change and two mutations, then reconnects.
test(
  "safe delete: flag and capability: already open: the flag does not reconnect either socket and the earlier page keeps its unsent edits across a delete and restore",
  alreadyOpenEditor
);

// SLOW(>=2s): an offline tab returns after stopping B, and both tabs' HTTP edits are answered.
test(
  `safe delete: flag and capability: returning tab: a page of ${builds.b} that comes back after a delete and a restore is refused its socket and its queued edit 409 EARLIER_PAGE_REFUSED and keeps its saved rows, and a page of ${builds.a} is refused its count-0 edit DOCUMENT_DELETED_SINCE_READ and keeps it`,
  restoredReturningTab
);

// SLOW(>=2s): the earlier tab's text and queued write answers follow its cache window.
test(
  `safe delete: flag and capability: deleted on return: a page of ${builds.b} that comes back to a deleted document reads 410 ARTIFACT_DELETED, is refused its queued edit and keeps its saved rows`,
  deletedReturningTab
);

// SLOW(>=2s): the earlier page loads and connects before its typing reaches Postgres.
test(
  `safe delete: flag and capability: count 0: ${builds.b}'s page stores typing when writable and refuses it when read-only`,
  countZeroEditor
);

// SLOW(>=2s): a real restore, a current page's socket and HTTP edit, and two buildless requests.
test(
  `safe delete: flag and capability: other callers: a page of ${builds.a} and a request with no page build store what they write to a restored document at count 1, and are refused DOCUMENT_DELETED_SINCE_READ at count 0`,
  otherCallers
);

test(
  "safe delete: unknown event type: a page of this tree's build draws an event of a type no build knows as a readable line naming the type in Pins, History and Activity, with no TypeError",
  unknownEventType
);

// SLOW(>=2s): the earlier page types through two document-list refetches and then reloads.
test(
  `safe delete: earlier page keeps its rows: a page of ${builds.b} typing through a delete and a restore gets no 4409 or 4410, keeps each character its document took in a saved row or doc_updates, and doc_updates holds nothing it typed after the delete`,
  earlierInput
);

test("safe delete: a page of S1 or later keeps its rows", capableInput);

// SLOW(>=2s): a restore settles a stored draft before either editor opens its next socket.
test(
  "safe delete: three texts: restore settles text A, keeps offline text B, and stores new text C",
  threeTexts
);

// SLOW(>=2s): both Dispatch processes stop before the previous release checks the migrated database and starts again.
test("safe delete: rollback", rollback);

// SLOW(>=2s): the S1 merge's versions checks the database migrated by Dispatch A.
test("safe delete: S1 merge rollback control", rollbackS1Merge);

// SLOW(>=2s): both directions open writable editors, then resume the offline pages after a delete and restore.
test("safe delete: pages", rollbackPages);

// SLOW(>=2s): a real browser writes and waits for the store, deletes through the dialog, then restores through the deleted page.
test("safe delete: release smoke: page delete and restore", smokePageDeleteRestore);

// SLOW(>=2s): the checkout's CLI makes four separate invocations against the serving build, with its own personal token.
test("safe delete: release smoke: CLI delete and restore", smokeCliDeleteRestore);

// SLOW(>=2s): try the stale socket with the actual earlier text response during the same events.
test(
  "safe delete: earlier page keeps its rows: stale count-0 reconnect after restore stores no typing from after the delete",
  staleEarlierReconnect
);
