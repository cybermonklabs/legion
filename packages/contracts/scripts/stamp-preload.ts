// A `bun test` preload: the root bunfig.toml and each package's own bunfig.toml name it, so a test
// run with packages/contracts/generated missing or stale fails at once, naming `bun run contracts`
// and each path that differs, rather than in whichever module first reads an output.
import { resolve } from "node:path";
import { assertContractsFresh } from "./contracts-stamp";

assertContractsFresh(resolve(import.meta.dir, "../../.."));
