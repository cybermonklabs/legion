import { lateParts } from "../../components/late-parts";
import { importDialogParts } from "./dialog-parts-loader";

export const {
  load: loadDialogParts,
  reset: resetDialogParts,
  useParts: useDialogParts,
} = lateParts(() => importDialogParts());
