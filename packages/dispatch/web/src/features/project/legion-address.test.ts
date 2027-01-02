import { expect, test } from "bun:test";
import { legionAddressRefusal, trimmedLegionAddress } from "./legion-address";

const NOT_AN_ADDRESS = "Write an http or https address with a host and no path.";
const TOO_MUCH = "Leave out the user, the password, the query and the fragment.";

test.each([
  ["http://127.0.0.1:9731", undefined],
  [" https://legion.example/ ", undefined],
  ["legion.example:9731", NOT_AN_ADDRESS],
  ["legion", NOT_AN_ADDRESS],
  ["ftp://legion.example", NOT_AN_ADDRESS],
  ["http://127.0.0.1:9731/legion/v1/state", NOT_AN_ADDRESS],
  ["https://alice@legion.example", TOO_MUCH],
  ["https://alice:secret@legion.example", TOO_MUCH],
  ["https://legion.example?state", TOO_MUCH],
  ["https://legion.example#state", TOO_MUCH],
])("the Legion daemon's address %p is answered with %p", (typed, refusal) => {
  expect(legionAddressRefusal(typed)).toBe(refusal);
});

test("a daemon's address is saved without the spaces around it and without its last slash", () => {
  expect(trimmedLegionAddress(" https://legion.example/ ")).toBe("https://legion.example");
});
