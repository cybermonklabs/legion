import { join } from "node:path";
import { readFileSync } from "node:fs";
const contracts = "/work/src/legion/packages/contracts";
const manifest = JSON.parse(readFileSync(join(contracts, "package.json"), "utf8"));
Bun.plugin({
  name: "use checked-out contract sources and the pinned Zod",
  setup(build) {
    build.onResolve({filter: /^@legion\/contracts(?:\/|$)/}, ({path}) => {
      const sub = path.slice("@legion/contracts".length);
      const source = manifest.exports[` .${sub}`.trim()]?.bun;
      if (!source) throw Error(`No Bun contract export for ${path}`);
      return {path: join(contracts, source)};
    });
    build.onResolve({filter: /^zod$/}, () => ({path: Bun.resolveSync("zod", import.meta.dir)}));
  },
});
