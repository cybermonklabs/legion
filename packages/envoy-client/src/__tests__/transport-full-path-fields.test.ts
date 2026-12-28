import { expect, test } from "bun:test";
import shared from "../../../contracts/fixtures/subscribe-full-path-fields.json";
import { SUBSCRIBE_FIELD_TAKES_FULL_PATH } from "../transport";

test("the fields SUBSCRIBE_FIELD_TAKES_FULL_PATH marks true are the listener's full-path fields that the shared fixture lists", () => {
  const fullPath = Object.entries(SUBSCRIBE_FIELD_TAKES_FULL_PATH)
    .filter(([, takes]) => takes)
    .map(([field]) => field)
    .sort();

  expect(fullPath).toEqual([...shared.full_path_fields].sort());
});
