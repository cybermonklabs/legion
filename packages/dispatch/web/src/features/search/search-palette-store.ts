import { lateParts } from "../../components/late-parts";
import { importSearchPalette } from "./search-palette-loader";

export const {
  load: loadSearchPalette,
  reset: resetSearchPalette,
  useParts: useSearchPalette,
} = lateParts(() => importSearchPalette());
