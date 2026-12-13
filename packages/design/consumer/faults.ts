import { spawnSync } from "node:child_process";
import {
  cpSync,
  lstatSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { resolveBuiltFont } from "@legion/design/checks/font-hash";

const checkout = resolve(import.meta.dir, "../../..");
const consumerPath = "packages/design/consumer";
type Run = (args: readonly string[], cwd?: string) => string;
interface Fault {
  readonly name: string;
  readonly check: string;
  /** Matched against the check's stderr alone: a passing check logs its readings to stdout, and
   *  those can name the planted fault. */
  readonly diagnostic: RegExp;
  readonly plant: (root: string, run: Run) => void;
  readonly prepare?: (root: string, run: Run) => void;
  readonly argument?: string;
}
function put(root: string, path: string, text: string) {
  const file = join(root, path);
  mkdirSync(dirname(file), { recursive: true });
  writeFileSync(file, text);
}
function amend(root: string, path: string, change: (source: string) => string) {
  const file = join(root, path);
  const source = readFileSync(file, "utf8");
  const changed = change(source);
  if (source === changed) throw new Error(`Fault did not change ${file}`);
  writeFileSync(file, changed);
}
function prepend(root: string, path: string, source: string) {
  amend(root, path, (text) => `${source}\n${text}`);
}
const source = (name: string) => `${consumerPath}/src/${name}`;
const helperSource = "packages/dispatch/web/src/consumer-product-fault.ts";
function importProduct(root: string, from: string) {
  put(root, helperSource, "export const consumerProductFault = 8519;\n");
  const specifier = relative(dirname(join(root, from)), join(root, helperSource)).replace(
    /\.ts$/,
    ""
  );
  prepend(
    root,
    from,
    `import { consumerProductFault } from ${JSON.stringify(specifier)}; console.log(consumerProductFault);`
  );
}
function buildConsumer(root: string, run: Run) {
  run(["bun", "run", "build"], join(root, consumerPath));
}
function buildBoth(root: string, run: Run) {
  run(["bun", "run", "build:web"], join(root, "packages/dispatch"));
  buildConsumer(root, run);
}
function tokenChange(root: string) {
  amend(root, "packages/design/css/tokens.css", (text) =>
    text.replace(/(--color-root-ink:\s*)#[a-f\d]+/gi, "$1#705030")
  );
}
function prepareTokens(root: string, run: Run) {
  buildBoth(root, run);
  run(
    ["bun", "driver.ts", "--check", "snapshot-tokens", join(root, "before-tokens.json")],
    join(root, consumerPath)
  );
}
function copyControl(root: string, target: string, renamed = false) {
  const original = readFileSync(
    join(root, "packages/design/src/components/StepButton.tsx"),
    "utf8"
  );
  put(root, target, renamed ? original.replaceAll("StepButton", "DifferentButton") : original);
}

function copySwatch(root: string, target: string) {
  const palette = readFileSync(join(root, "packages/design/src/theme/palette.ts"), "utf8");
  const swatch = palette.match(/export const WHITE\s*=\s*([^;]+);/);
  if (!swatch) throw new Error("The shared WHITE swatch is absent");
  put(
    root,
    target,
    `const swatch = (...values: number[]) => values; export const consumerWhite = ${swatch[1]};`
  );
}

function copyFont(root: string, target: string) {
  cpSync(join(root, "packages/design/fonts/inter/InterVariable-subset.woff2"), join(root, target));
}

function reExport(root: string, target: string) {
  put(root, target, 'export { StepButton } from "@legion/design/components/StepButton";');
}

function rawSharedColour(root: string) {
  amend(root, "packages/design/src/components/StepButton.tsx", (text) =>
    text.replace("className={", 'className={"bg-white " + ')
  );
}

export const consumerFaults: readonly Fault[] = [
  {
    name: "direct-product-import",
    check: "dependencies",
    diagnostic: /dependency-closure:.*consumer-product-fault/s,
    plant(root) {
      importProduct(root, source("main.tsx"));
    },
  },
  {
    name: "transitive-product-import",
    check: "dependencies",
    diagnostic: /dependency-closure:.*consumer-product-fault/s,
    plant(root) {
      put(root, "packages/design/src/consumer-product-helper.ts", "export const helper = true;\n");
      importProduct(root, "packages/design/src/consumer-product-helper.ts");
      prepend(root, "packages/design/src/config.ts", 'import "./consumer-product-helper";');
    },
  },
  {
    name: "second-react-resolution",
    check: "module-graphs",
    diagnostic: /single-react: react resolves to 2 roots/,
    plant(root, run) {
      const react = join(root, consumerPath, "node_modules/react");
      if (!lstatSync(react).isSymbolicLink())
        throw new Error(`${react} is not the symlink this fault replaces`);
      const original = realpathSync(react);
      rmSync(react);
      cpSync(original, react, { recursive: true });
      buildConsumer(root, run);
    },
  },
  {
    name: "missing-palette-import",
    check: "module-graphs",
    diagnostic:
      /module-graph: the source maps of .* hold no .*packages\/design\/src\/theme\/palette\.ts/,
    plant(root, run) {
      amend(root, source("families.tsx"), (text) =>
        text.replace('import * as palette from "@legion/design/theme/palette";\n', "")
      );
      amend(root, source("families.tsx"), (text) =>
        text.replace(/\n *<section aria-label="Shared palette"[\s\S]*?<\/section>/, "")
      );
      buildConsumer(root, run);
    },
  },
  {
    name: "raw-consumer-colour",
    check: "raw-colours",
    diagnostic: /raw-colours:.*raw-fault.tsx:.*bg-white/s,
    plant(root) {
      put(
        root,
        source("raw-fault.tsx"),
        'export const RawFault = () => <div className="bg-white" />;'
      );
    },
  },
  {
    name: "raw-shared-control-colour",
    check: "raw-colours",
    diagnostic: /raw-colours:.*StepButton.tsx:.*bg-white/s,
    plant(root) {
      rawSharedColour(root);
    },
  },
  {
    name: "hand-written-table",
    check: "one-definition",
    diagnostic: /one-definition:.*table-fault.tsx.*table/s,
    plant(root) {
      put(
        root,
        source("table-fault.tsx"),
        "export const AnotherTable = () => <table><tbody><tr><td>Copy</td></tr></tbody></table>;"
      );
    },
  },
  {
    name: "undeclared-token",
    check: "theme-tokens",
    diagnostic: /theme-tokens:.*token-fault.tsx.*missing-consumer-role/s,
    plant(root) {
      put(
        root,
        source("token-fault.tsx"),
        'export const TokenFault = () => <div className="bg-missing-consumer-role" />;'
      );
    },
  },
  {
    name: "unregistered-pair",
    check: "text-on-background",
    diagnostic:
      /text-on-background:.*pair-fault.tsx.*unregistered pair textSecondaryOnSurface on calloutDangerBg/s,
    plant(root) {
      put(
        root,
        source("pair-fault.tsx"),
        'import { textSecondaryOnSurface, calloutDangerBg } from "@legion/design/theme/shell-classes"; export const PairFault = () => <div className={calloutDangerBg}><p className={textSecondaryOnSurface}>Unregistered pairing</p></div>;'
      );
    },
  },
  {
    name: "contrast-in-both-schemes",
    check: "contrast",
    diagnostic: /contrast:.*consumer unreadable pair.*light.*consumer unreadable pair.*dark/s,
    plant(root) {
      put(
        root,
        source("contrast-fault.ts"),
        'import { pair, registerText } from "@legion/design/theme/classes"; import { WHITE } from "@legion/design/theme/palette"; registerText("consumer unreadable pair", pair(WHITE), pair(WHITE));'
      );
      prepend(root, `${consumerPath}/design-app.ts`, 'import "./src/contrast-fault";');
    },
  },
  {
    name: "sideways-page-overflow",
    check: "layout",
    diagnostic:
      /layout:.*(?:page-scroll|scrolls sideways|sideways).*overflow-fault|layout:.*overflow-fault.*(?:page-scroll|scrolls sideways|sideways)/s,
    plant(root, run) {
      amend(
        root,
        source("main.tsx"),
        (text) =>
          `${text}\nconst overflow = document.createElement("div"); overflow.dataset.testid = "overflow-fault"; overflow.style.width = "4000px"; overflow.textContent = "Overflow fault"; document.body.append(overflow);\n`
      );
      buildConsumer(root, run);
    },
  },
  {
    name: "closed-chip-group-over-cap",
    check: "layout",
    diagnostic:
      /layout: consumer in \w+ at \d+: group-over-cap \[data-layout-group="cap-fault"\] at .*: shows 11 entries; the cap is 10/,
    plant(root, run) {
      amend(
        root,
        source("main.tsx"),
        (text) =>
          `${text}\nconst group = document.createElement("div"); group.dataset.layoutGroup = "cap-fault"; for (let i = 0; i < 11; i++) { const chip = document.createElement("span"); chip.textContent = "Chip " + i; group.append(chip); } document.body.append(group);\n`
      );
      buildConsumer(root, run);
    },
  },
  {
    name: "refused-press-runs",
    check: "browser",
    diagnostic: /Ran 1 sample[\s\S]*Ran 2 samples/,
    plant(root, run) {
      amend(root, "packages/design/src/components/RefusableButton.tsx", (text) =>
        text.replace(/ *if \(refusal !== null\) \{[\s\S]*?return;\n *\}\n/, "")
      );
      buildConsumer(root, run);
    },
  },
  {
    name: "missing-package-source-registration",
    check: "built-classes",
    diagnostic: /built-classes:.*has no rule in the built stylesheet/s,
    plant(root, run) {
      amend(root, "packages/design/css/tokens.css", (text) =>
        text.replace('@source "../src";', "")
      );
      buildConsumer(root, run);
    },
  },
  {
    name: "shared-token-change",
    check: "token-stability",
    argument: "before-tokens.json",
    diagnostic: /token-stability:.*--color-root-ink.*changed/s,
    prepare: prepareTokens,
    plant(root, run) {
      tokenChange(root);
      buildBoth(root, run);
      run(
        ["bun", "driver.ts", "--check", "token-propagation", join(root, "before-tokens.json")],
        join(root, consumerPath)
      );
    },
  },
  {
    name: "copied-token-override-blocks-propagation",
    check: "token-propagation",
    argument: "before-tokens.json",
    diagnostic: /token-propagation: consumer --color-root-ink.*emitted value stayed/,
    prepare: prepareTokens,
    plant(root, run) {
      const tokens = readFileSync(join(root, "packages/design/css/tokens.css"), "utf8");
      const original = [...tokens.matchAll(/--color-root-ink:\s*(#[a-f\d]+)/gi)].map(
        (match) => match[1]
      );
      if (original.length !== 2) throw new Error("Expected light and dark root ink declarations");
      amend(
        root,
        source("styles.css"),
        (text) =>
          `${text}\n:root { --color-root-ink: ${original[0]}; } @media (prefers-color-scheme: dark) { :root { --color-root-ink: ${original[1]}; } }`
      );
      tokenChange(root);
      buildBoth(root, run);
    },
  },
  {
    name: "missing-shipped-font",
    check: "font-load",
    diagnostic: /font-load: \S+\.woff2: Error: .*NetworkError/,
    plant(root) {
      rmSync(resolveBuiltFont(join(root, consumerPath, "dist")));
    },
  },
  {
    name: "copied-token-table",
    check: "copy-search",
    diagnostic: /copy-search:.*copied-tokens.ts.*token/s,
    plant(root) {
      put(
        root,
        source("copied-tokens.ts"),
        'export const copiedRoles = { surface: "a", canvas: "b", "ink-primary": "c" };'
      );
    },
  },
  {
    name: "copied-swatch",
    check: "copy-search",
    diagnostic: /copy-search:.*copied-swatch.ts.*swatch/s,
    plant(root) {
      copySwatch(root, source("copied-swatch.ts"));
    },
  },
  {
    name: "copied-font-bytes",
    check: "copy-search",
    diagnostic: /copy-search:.*copied-font.woff2.*font/s,
    plant(root) {
      copyFont(root, source("copied-font.woff2"));
    },
  },
  {
    name: "copied-control-definition",
    check: "copy-search",
    diagnostic: /copy-search:.*copied-step.tsx.*StepButton/s,
    plant(root) {
      copyControl(root, source("copied-step.tsx"));
    },
  },
  {
    name: "compatibility-re-export",
    check: "copy-search",
    diagnostic: /copy-search:.*re-export-fault.ts.*re-export/s,
    plant(root) {
      reExport(root, source("re-export-fault.ts"));
    },
  },
  {
    name: "renamed-control-structural-copy",
    check: "copy-search",
    diagnostic: /copy-search:.*renamed-step.tsx.*(?:structural|StepButton.tsx)/s,
    plant(root) {
      copyControl(root, source("renamed-step.tsx"), true);
    },
  },
];

export async function runFaults() {
  if (!process.env.TMPDIR) throw new Error("TMPDIR is required for isolated consumer faults");
  const evidence = process.env.DESIGN_EVIDENCE_DIR;
  for (const fault of consumerFaults) {
    const temporary = mkdtempSync(join(process.env.TMPDIR, "consumer-fault-"));
    const root = join(temporary, "checkout");
    // A browser check saves its page even when it fails, under the names the clean run used.
    const env = evidence
      ? { ...process.env, DESIGN_EVIDENCE_DIR: join(evidence, "faults", fault.name) }
      : process.env;
    const run: Run = (args, cwd = root) => {
      console.log(`FAULT COMMAND (${cwd}): ${args.join(" ")}`);
      const result = spawnSync(args[0], args.slice(1), {
        cwd,
        encoding: "utf8",
        env,
        maxBuffer: 64 * 1024 * 1024,
      });
      process.stdout.write(result.stdout ?? "");
      process.stderr.write(result.stderr ?? "");
      if (result.status !== 0)
        throw new Error(`${fault.name}: prerequisite exited ${result.status}: ${args.join(" ")}`);
      return result.stdout;
    };
    try {
      cpSync(checkout, root, {
        recursive: true,
        filter: (path) =>
          !relative(checkout, path)
            .split("/")
            .some((part) => ["node_modules", ".git", ".jj"].includes(part)),
      });
      run(["bun", "install", "--frozen-lockfile"]);
      fault.prepare?.(root, run);
      fault.plant(root, run);
      const args = [
        "bun",
        "driver.ts",
        "--check",
        fault.check,
        ...(fault.argument ? [join(root, fault.argument)] : []),
      ];
      const cwd = join(root, consumerPath);
      console.log(`FAULT CHECK ${fault.name} (${cwd}): ${args.join(" ")}`);
      const result = spawnSync(args[0], args.slice(1), {
        cwd,
        encoding: "utf8",
        env,
        maxBuffer: 64 * 1024 * 1024,
      });
      const output = `${result.stdout ?? ""}\n${result.stderr ?? ""}`;
      process.stdout.write(output);
      if (
        result.status === null ||
        result.status === 0 ||
        !fault.diagnostic.test(result.stderr ?? "")
      )
        throw new Error(
          `${fault.name}: ${fault.check} exited ${result.status}; required diagnostic on stderr ${fault.diagnostic}`
        );
      console.log(
        `PASS fault ${fault.name}: ${fault.check} exited ${result.status}; diagnostic ${fault.diagnostic}`
      );
    } finally {
      rmSync(temporary, { recursive: true, force: true });
    }
  }
}

function descendants(root: string): string[] {
  return readdirSync(root, { withFileTypes: true }).flatMap((entry) => {
    const path = join(root, entry.name);
    return entry.isDirectory() ? descendants(path) : [path];
  });
}

/** `path` with its symbolic links resolved, or `undefined` where nothing is there. */
function existingRealpath(path: string): string | undefined {
  try {
    return realpathSync(path);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
}

/** Throws, naming both paths, unless `DESIGN_FAULT_CLONE` names `checkout`: dispatch-faults.sh
 *  sets it to the fresh clone it made, and in any other checkout a planted fault would overwrite
 *  the files of a tree someone works in. */
function refuseOutsideFaultClone() {
  const target = realpathSync(checkout);
  const clone = process.env.DESIGN_FAULT_CLONE;
  const named = clone ? existingRealpath(clone) : undefined;
  if (named === target) return;
  const given = !clone
    ? "unset"
    : `"${clone}"${named === undefined ? ", which does not exist" : `, which is ${named}`}`;
  throw new Error(
    `--plant-dispatch refused: it writes into ${target}, the checkout holding faults.ts, ` +
      "and plants only in the fresh clone dispatch-faults.sh makes and names in " +
      `DESIGN_FAULT_CLONE; DESIGN_FAULT_CLONE is ${given}`
  );
}

/** These mutators write into `checkout`; `refuseOutsideFaultClone` keeps them to the clone
 *  dispatch-faults.sh makes. */
function plantDispatch(name: string) {
  refuseOutsideFaultClone();
  const appSource = "packages/dispatch/web/src";
  const extension = name === "copied-font" ? "woff2" : name === "copied-control" ? "tsx" : "ts";
  const path = `${appSource}/consumer-${name}-fault.${extension}`;
  switch (name) {
    case "changed-baseline": {
      const baseline = descendants(join(checkout, "packages/dispatch/e2e/__screenshots__")).find(
        (file) => file.endsWith(".png")
      );
      if (!baseline) throw new Error("No visual baseline exists to mutate");
      writeFileSync(
        baseline,
        Buffer.concat([readFileSync(baseline), Buffer.from("baseline fault")])
      );
      put(checkout, "baseline-fault-path.txt", relative(checkout, baseline));
      return;
    }
    case "copied-swatch":
      copySwatch(checkout, path);
      break;
    case "copied-token-table":
      put(
        checkout,
        path,
        'export const copiedRoles = { canvas: "a", surface: "b", "ink-primary": "c" };'
      );
      break;
    case "copied-font":
      copyFont(checkout, path);
      break;
    case "copied-control":
      copyControl(checkout, path);
      break;
    case "re-export":
      reExport(checkout, path);
      break;
    case "raw-colour":
      rawSharedColour(checkout);
      return;
    case "event-import":
      put(
        checkout,
        "packages/design/tests/consumer-event-fault.test.tsx",
        'import { fireEvent } from "@testing-library/react"; export const consumerEventFault = fireEvent;'
      );
      return;
    case "removed-export":
      amend(checkout, "packages/design/src/config.ts", (text) =>
        text.replace("export function configureDesign(", "export function removedConfigureDesign(")
      );
      return;
    case "incompatible-prop":
      amend(checkout, `${appSource}/features/artifacts/CreateDocument.tsx`, (text) =>
        text.replace("refusal={null}", "refusal={8519}")
      );
      return;
    default:
      throw new Error(`Unknown Dispatch fault: ${name}`);
  }
  put(checkout, "dispatch-fault-path.txt", path);
}

if (import.meta.main) {
  try {
    const [mode, argument] = process.argv.slice(2);
    if (mode === "--plant-dispatch") plantDispatch(argument);
    else if (mode === "--baseline-check") {
      const args = [
        "git",
        "diff",
        "--name-status",
        "--find-renames",
        argument,
        "HEAD",
        "--",
        "packages/dispatch/e2e/__screenshots__",
      ];
      console.log(`COMMAND (${checkout}): ${args.join(" ")}`);
      const result = spawnSync(args[0], args.slice(1), { cwd: checkout, encoding: "utf8" });
      if (result.status !== 0)
        throw new Error(`baseline-integrity comparison exited ${result.status}: ${result.stderr}`);
      if (result.stdout.trim())
        throw new Error(`baseline-integrity: baseline paths changed:\n${result.stdout}`);
      console.log("baseline-integrity: no baseline path changed");
    } else throw new Error("usage: faults.ts --plant-dispatch <name> | --baseline-check <base>");
  } catch (error) {
    console.error(String(error));
    process.exitCode = 1;
  }
}
