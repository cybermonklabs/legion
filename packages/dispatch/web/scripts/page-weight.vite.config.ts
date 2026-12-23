import { mergeConfig, type Plugin } from "vite";
import base from "../vite.config";

const moduleGraph: Plugin = {
  name: "page-weight-module-graph",
  apply: "build",
  generateBundle() {
    const modules: Record<string, { imported: string[]; dynamicImported: string[] }> = {};
    for (const id of this.getModuleIds()) {
      const info = this.getModuleInfo(id);
      if (info === null) continue;
      modules[id] = {
        imported: [...info.importedIds],
        dynamicImported: [...info.dynamicallyImportedIds],
      };
    }
    this.emitFile({
      type: "asset",
      fileName: "module-graph.json",
      source: JSON.stringify(modules),
    });
  },
};

export default mergeConfig(base, { plugins: [moduleGraph] });
