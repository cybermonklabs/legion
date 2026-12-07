import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { resolve } from "node:path";
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { drift, inventory } from "../../../scripts/contracts/drift";
import { fixtureSuite } from "../../../scripts/contracts/fixture";
import { goDirectoriesOf, resolveInputs } from "../../../scripts/contracts/inputs";
import { checkRegister } from "../../../scripts/contracts/register-check";
import { reportProblems } from "../../../scripts/contracts/report";
import { sourcePathProblems } from "../../../scripts/contracts/sources";
import { spawn } from "../../../scripts/contracts/spawn";
import {
  collectSteps,
  orderSteps,
  type PlannedStep,
  runSteps,
  stepProblems,
} from "../../../scripts/contracts/steps";
import { type Entry, FIXTURE_REGISTER, fileId, loadRegister } from "./contracts-register";

// The rows `generated Go types follow the fixture register`: the test entry's oapi-codegen step
// writes the Go types of its document into the independent module
// packages/contracts/scripts/testdata/gotypes, whose decode test reads the committed copy
// (docs/contracts.md, "The commit rule"). No command reads the fixture register, so this file's
// setup runs the entry's steps through it with the code of `bun run contracts`, in the order that
// code gives them, into a directory of its own. Its rows hold what they wrote with the checks of
// `bun run contracts:check`: the register's rules with the pins, the outputs, the report parts,
// and the commit rule's header and drift, which name the committed Go file where it differs.
// drift's message says to run `bun run contracts`, which reads contracts/register alone; for this
// file, run the entry's two steps by hand from the repository root, with `$dir` a scratch
// directory, and commit the result:
//
//   GOWORK=off go -C packages/contracts/scripts/testdata/contracts-fixture run . --out "$dir/openapi.json" --values "$dir/values.json"
//   GOWORK=off go -C tools tool oapi-codegen -config ../packages/contracts/scripts/testdata/gotypes/oapi-codegen.yaml -o ../packages/contracts/scripts/testdata/gotypes/fixture/types_generated.go "$dir/openapi.json"

const root = resolve(import.meta.dir, "../../..");
const FIXTURE = "contracts-fixture";
const OAPI_TOOL = "github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen";
const GO_TYPES = "packages/contracts/scripts/testdata/gotypes/fixture/types_generated.go";

describe("generated Go types follow the fixture register", () => {
  // The check code starts git, go and bun with this process's environment, so the setup puts the
  // environment the fixture suite gives the command on this process (a home of its own, no git or
  // jj configuration of the host's, the programs themselves first on PATH), and the last hook puts
  // the host's back.
  const suite = fixtureSuite("contracts-gotypes");
  const out = temporaryDirectory("contracts-gotypes");
  const hostVersionControl = Object.keys(process.env).filter((name) => /^(GIT|JJ)_/.test(name));
  let restore: EnvironmentRestore | undefined;
  let entries: Entry[];
  let entry: Entry;
  let steps: PlannedStep[];

  // The emitter's `go run` and the tool's `go tool` build cold in a fresh Go cache, so the hook
  // keeps a guard of its own.
  beforeAll(() => {
    restore = captureEnvironment([...Object.keys(suite.environment), ...hostVersionControl]);
    for (const name of hostVersionControl) delete process.env[name];
    Object.assign(process.env, suite.environment);
    entries = loadRegister(root, FIXTURE_REGISTER);
    const found = entries.find((each) => fileId(each) === FIXTURE);
    if (found === undefined) throw new Error(`the fixture register holds no ${FIXTURE} entry`);
    entry = found;
    steps = collectSteps([entry]).steps;
    const ordered = orderSteps(
      [entry],
      steps,
      resolveInputs(root, steps, { go: false }),
      goDirectoriesOf(root, steps)
    );
    runSteps(ordered, root, out, { overlay: true });
  }, 240_000);
  afterAll(() => restore?.());

  test("the test entry runs oapi-codegen through its pinned tool into one Go file of the gotypes module", () => {
    const tools = entry.steps.filter((step) => step.generator.kind === "go-tool");
    expect(
      tools.map((step) => ({
        tool: step.generator.module,
        outputs: step.outputs.map((output) => output.path),
      }))
    ).toEqual([{ tool: OAPI_TOOL, outputs: [GO_TYPES] }]);
  });

  test("the register's rules hold the test entry, its pins among them", () => {
    expect([
      ...collectSteps([entry]).problems,
      ...stepProblems(root, steps),
      ...checkRegister(root, [entry], resolveInputs(root, steps, { go: false })),
    ]).toEqual([]);
  }, 60_000);

  test("an entry names each output the steps wrote and each output their generators list", () => {
    expect(inventory(root, out, steps, entries)).toEqual([]);
  }, 60_000);

  test("the report parts and the source paths hold the test document", () => {
    expect([
      ...reportProblems(root, out, [entry]),
      ...sourcePathProblems(root, out, [entry]),
    ]).toEqual([]);
  }, 60_000);

  // The commit rule reads only what git tracks, so the row first holds that git tracks the file.
  test("the committed Go file is the step's output, byte for byte, with its one-line header", () => {
    const listed = spawn(["git", "ls-files", "--", GO_TYPES], root);
    expect(listed.stderr).toBe("");
    expect(listed.stdout.trim()).toBe(GO_TYPES);
    expect(drift(root, out, [entry])).toEqual([]);
  }, 60_000);
});
