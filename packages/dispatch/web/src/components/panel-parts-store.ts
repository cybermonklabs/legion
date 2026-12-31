import { lateParts } from "./late-parts";
import { importPanelParts } from "./panel-parts-loader";

export const {
  load: loadPanelParts,
  reset: resetPanelParts,
  useParts: usePanelParts,
} = lateParts(() => importPanelParts());
