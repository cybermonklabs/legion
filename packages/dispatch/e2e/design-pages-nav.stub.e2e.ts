/** @stack stub The navigation routes use a fixed corpus of pinned and waiting items. */
import { designPageRows } from "./design-pages";
import { NAVIGATION } from "./page-column";

designPageRows([
  { name: "Navigation", path: "/", focusRoots: [`${NAVIGATION} div[data-palette="rail"]`] },
]);
