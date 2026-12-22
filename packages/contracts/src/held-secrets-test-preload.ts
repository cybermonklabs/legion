// A test preload for every package whose tests run code that holds secrets: each test starts with
// none held, so a value one test holds (a token a stub broker minted, a command's output used as a
// bearer) never scrubs a line another test pins. `bunfig.toml` in each such package names it.
import { afterEach, beforeEach } from "bun:test";
import { forgetHeldSecrets } from "./held-secrets";

// On Bun 1.4.4 an afterEach that throws skips the afterEach hooks after it, this one among them:
// the next test's beforeEach then forgets what that test held. A beforeEach that always forgot
// would also forget what a file's beforeAll holds for its first test.
let forgotten = true;
beforeEach(() => {
  if (!forgotten) forgetHeldSecrets();
  forgotten = false;
});
afterEach(() => {
  forgetHeldSecrets();
  forgotten = true;
});
