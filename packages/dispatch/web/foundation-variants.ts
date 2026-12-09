import type { Plugin } from "vite";

/**
 * The foundation measurement (`src/components/foundation/foundation.ts`):
 * every module under `src/components/foundation/` is free of side effects. Each control kind's
 * module there picks its variant by `import.meta.env.VITE_FOUNDATION`, which the build folds, so
 * only the chosen variant's module is used; marked free of side effects, a variant the build does
 * not use is never run, so nothing it imports - its library, and Mantine's stylesheet, which a
 * stylesheet import keeps in any build that runs the module importing it - reaches the bundle.
 * The app's and the standalone probe's Vite configs both use this plugin.
 */
export const foundationVariants: Plugin = {
  name: "foundation-variants",
  apply: "build",
  transform(_source, id) {
    if (!/\/web\/src\/components\/foundation\/[^?]+\.tsx?(\?|$)/.test(id)) return;
    return { moduleSideEffects: false };
  },
};
