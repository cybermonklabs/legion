import { lateParts } from "../../components/late-parts";
import { importAccessPanel } from "./access-panel-loader";

export const {
  load: loadAccessPanel,
  reset: resetAccessPanel,
  useParts: useAccessPanel,
} = lateParts(() => importAccessPanel());
