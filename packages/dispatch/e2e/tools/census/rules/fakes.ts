/** Job: the browser harness's launcher starts a Go fake in the place of each product the
 *  dashboard reaches, and no run of the suite says which fake stands in for which product or which
 *  contract test holds it to that product, so this rule lists them from the launcher's registry.
 *
 *  The rule reads the `fakes` population: `packages/envoy/internal/dispatchstack/fakes.json`, which
 *  names for each product its fake's package, the Go file of the fake's contract test and the
 *  `go test` command that runs that test, and the Go files of the tree the registry names, which
 *  say whether each fake and each contract test file it names stands in the tree. An item is one
 *  entry of the registry, in the registry's order: the product, the fake's package, the contract
 *  test file, and the directory and the variables the command runs with, then the command.
 *
 *  The items are a listing (`lists`), held to no baseline. A registry that does not parse as a
 *  list of fakes, names no fake of envoy, github, broker or embedder, or names a fake with no Go
 *  file of its own in the tree or a contract test file the tree does not hold makes `find` throw,
 *  naming the registry and each fault, and the census exits 1 with it.
 */

import { fakesRegistryPath } from "../files";
import { type CensusFile, type Item, oneLine, type Rule } from "../rule";

/** The products whose fakes the registry must name. */
const products = ["envoy", "github", "broker", "embedder"] as const;

/** One entry of the registry, as the rule reads it. */
type Fake = {
  readonly product: string;
  readonly fake: string;
  readonly contractTestFile: string;
  readonly dir: string;
  readonly variables: readonly string[];
  readonly command: string;
};

/** The members of an entry of the registry the rule reads. */
type EntryMember = "product" | "fake" | "contractTestFile" | "dir" | "env" | "command";

/** An entry of the registry as JSON.parse returns it: an object whose members are unread. */
type ParsedEntry = { readonly [member in EntryMember]?: unknown };

/** `value` as the string member `name` of the registry's entry `at`; throws where it is none. */
function stringMember(value: unknown, name: string, at: string): string {
  if (typeof value !== "string") throw new Error(`${at} holds no string "${name}"`);
  return value;
}

/** The registry's entries, in its order; throws where its text is no registry. */
function entriesOf(text: string): Fake[] {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch (error) {
    throw new Error(`does not parse: ${error instanceof Error ? error.message : String(error)}`);
  }
  const list =
    typeof parsed === "object" && parsed !== null && "fakes" in parsed ? parsed.fakes : undefined;
  if (!Array.isArray(list)) throw new Error(`holds no "fakes" list`);
  return list.map((value: unknown, index): Fake => {
    const at = `fakes[${index}]`;
    if (typeof value !== "object" || value === null || Array.isArray(value)) {
      throw new Error(`${at} is no object`);
    }
    const entry = value as ParsedEntry;
    const env = entry.env ?? {};
    if (
      typeof env !== "object" ||
      env === null ||
      Array.isArray(env) ||
      Object.values(env).some((variable) => typeof variable !== "string")
    ) {
      throw new Error(`${at} holds an "env" that is no object of strings`);
    }
    return {
      product: stringMember(entry.product, "product", at),
      fake: stringMember(entry.fake, "fake", at),
      contractTestFile: stringMember(entry.contractTestFile, "contractTestFile", at),
      dir: stringMember(entry.dir, "dir", at),
      variables: Object.keys(env),
      command: stringMember(entry.command, "command", at),
    };
  });
}

/** Whether a path is a Go file of the package `directory` that is no test. */
function isPackageFile(path: string, directory: string): boolean {
  return (
    path.startsWith(`${directory}/`) &&
    !path.slice(directory.length + 1).includes("/") &&
    path.endsWith(".go") &&
    !path.endsWith("_test.go")
  );
}

/** Each fault of the registry's entries against the tree's files: a product it names no fake of,
 *  a fake with no Go file of its own, and a contract test file the tree does not hold. */
function faultsOf(fakes: readonly Fake[], files: readonly CensusFile[]): string[] {
  const paths = new Set(files.map((file) => file.path));
  const named = new Set(fakes.map((fake) => fake.product));
  const faults = products
    .filter((product) => !named.has(product))
    .map((product) => `names no fake of ${product}`);
  for (const { product, fake, contractTestFile } of fakes) {
    if (!files.some((file) => isPackageFile(file.path, fake))) {
      faults.push(`the fake of ${product}, ${fake}, is no Go package of the tree`);
    }
    if (!paths.has(contractTestFile)) {
      faults.push(`the contract test file of ${product}, ${contractTestFile}, is not in the tree`);
    }
  }
  return faults;
}

/** An entry's item: its product, fake, contract test file, and where and how the test runs. */
function itemOf({ product, fake, contractTestFile, dir, variables, command }: Fake): Item {
  const set = variables.length === 0 ? "" : ` with ${variables.join(", ")} set`;
  return {
    file: fakesRegistryPath,
    content: oneLine(
      `${product}: ${fake}, contract test ${contractTestFile}, run in ${dir}${set}: ${command}`
    ),
  };
}

export const rule: Rule = {
  id: "fakes",
  summary:
    "the Go fake the browser harness starts for each product, its contract test file and the command that runs that test",
  reads: ["fakes"],
  counts: false,
  lists: true,
  find(files) {
    const registry = files.find((file) => file.path === fakesRegistryPath);
    if (registry === undefined) throw new Error(`${fakesRegistryPath} is not in the tree`);
    let fakes: Fake[];
    try {
      fakes = entriesOf(registry.text);
    } catch (error) {
      throw new Error(
        `${fakesRegistryPath}: ${error instanceof Error ? error.message : String(error)}`
      );
    }
    const faults = faultsOf(fakes, files);
    if (faults.length > 0) throw new Error(`${fakesRegistryPath}: ${faults.join("; ")}`);
    return fakes.map(itemOf);
  },
};
