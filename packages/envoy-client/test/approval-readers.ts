import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join, sep } from "node:path";

type Json = Record<string, unknown>;

export function captured(name: string): Record<string, unknown> {
  return JSON.parse(
    readFileSync(
      new URL(`../../contracts/fixtures/approval-readers/${name}`, import.meta.url),
      "utf8"
    )
  ) as Record<string, unknown>;
}

export const ADDED = {
  carried_from_version: 1,
  current_sha256: "a".repeat(64),
  digest_owed: false,
  a_member_no_release_names: { nested: [1, "two", null] },
};

export function withAddedApproval(body: Json): Json {
  const { approval } = body;
  return {
    ...body,
    another_member_no_release_names: true,
    approval: { ...(approval as Json), ...ADDED },
  };
}

interface Inventory {
  readonly readers: readonly {
    readonly id: string;
    readonly anchors: readonly (readonly [string, string])[];
  }[];
  readonly shape_parsers: readonly string[];
  readonly deployed_sources: readonly string[];
}

export interface DeployedApprovalReaders {
  readonly unregistered: readonly string[];
  readonly deadAnchors: readonly string[];
}

const PACKAGES = join(import.meta.dir, "..", "..");

export function deployedApprovalReaders(packageDir: string): DeployedApprovalReaders {
  const inventory = JSON.parse(
    readFileSync(new URL("../../contracts/testdata/approval-readers.json", import.meta.url), "utf8")
  ) as Inventory;
  const roots = inventory.deployed_sources.filter((root) => root.startsWith(`${packageDir}/`));
  if (roots.length === 0) throw new Error(`the inventory scans no tree of ${packageDir}`);
  const anchored = new Set(
    inventory.readers.flatMap((reader) => reader.anchors.map(([file]) => file))
  );
  const parserName = new RegExp(`\\b(${inventory.shape_parsers.join("|")})\\b`);
  const readers = roots.flatMap((root) => {
    const sources = (readdirSync(join(PACKAGES, root), { recursive: true }) as string[])
      .map((file) => `${root}/${file.split(sep).join("/")}`)
      .filter(
        (file) =>
          /\.tsx?$/.test(file) &&
          !/\.test\.tsx?$/.test(file) &&
          !file.includes("/__tests__/") &&
          !file.includes("/test/") &&
          !file.includes("/testdata/")
      );
    if (sources.length === 0) throw new Error(`${root} holds no file the scan reads`);
    return sources.filter((file) => parserName.test(readFileSync(join(PACKAGES, file), "utf8")));
  });
  const deadAnchors = inventory.readers.flatMap((reader) =>
    reader.anchors
      .filter(([file]) => roots.some((root) => file.startsWith(`${root}/`)))
      .filter(([file, text]) => {
        const path = join(PACKAGES, file);
        return text === "" || !existsSync(path) || !readFileSync(path, "utf8").includes(text);
      })
      .map(([file, text]) => `${reader.id}: ${file}: ${JSON.stringify(text)}`)
  );
  return { unregistered: readers.filter((file) => !anchored.has(file)), deadAnchors };
}
