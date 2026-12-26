import { readFileSync } from "node:fs";
import { join } from "node:path";

import type { BlockSchema } from "../../../web/src/api/types";
import { schemaCreatable } from "../../../web/src/features/doc/schema-creatable";
import { admits, readLiveFleet } from "../../schema-admission";

const cases: { build: string; rows: string }[] = await Bun.stdin.json();
const results = await Promise.all(
  cases.map(async ({ build, rows }) => {
    const manifest: BlockSchema = JSON.parse(
      readFileSync(join(build, "pmdoc/schema/blocks.json"), "utf8")
    );
    const live = await readLiveFleet(async () => rows);
    return admits({ version: manifest.version, creatable: schemaCreatable(manifest) }, live);
  })
);
process.stdout.write(JSON.stringify(results));
