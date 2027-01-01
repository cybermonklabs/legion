import { writeFileSync } from "node:fs";
import base from "./vite.config";

const resolved = base as { plugins: unknown[] };
export default {
  ...resolved,
  plugins: [
    ...resolved.plugins,
    {
      name: "zz-modules",
      apply: "build",
      generateBundle(_options: unknown, bundle: Record<string, any>) {
        const out: Record<string, unknown> = {};
        for (const [file, chunk] of Object.entries(bundle)) {
          if (chunk.type !== "chunk") continue;
          out[file] = {
            dynamicImports: chunk.dynamicImports,
            imports: chunk.imports,
            isEntry: chunk.isEntry,
            modules: Object.fromEntries(
              Object.entries(chunk.modules).map(([id, module]) => [id, (module as any).renderedLength])
            ),
            size: chunk.code.length,
          };
        }
        writeFileSync(process.env.ZZ_OUT as string, JSON.stringify(out));
      },
    },
  ],
};
