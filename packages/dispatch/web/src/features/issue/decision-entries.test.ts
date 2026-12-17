import { expect, test } from "bun:test";

import type { IssueDecisions } from "../../api/types";
import { withEntries } from "./decision-entries";

const KEY = "CORE-1";

// This build's server answers `entries`, and they are what every view reads: the read is handed
// on with them as they came.
test("a read that carries entries keeps them as they came", () => {
  const read: IssueDecisions = { decisions: [], document: null, entries: [], open_questions: [] };
  expect(withEntries(read, KEY).entries).toBe(read.entries);
});
