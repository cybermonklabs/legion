import { afterEach, beforeEach } from "bun:test";
import { forgetHeldSecrets } from "./held-secrets";

let forgotten = true;
beforeEach(() => {
  if (!forgotten) forgetHeldSecrets();
  forgotten = false;
});
afterEach(() => {
  forgetHeldSecrets();
  forgotten = true;
});
