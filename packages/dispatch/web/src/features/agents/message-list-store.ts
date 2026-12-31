import { lateParts } from "../../components/late-parts";
import { importMessageList } from "./message-list-loader";

export const {
  load: loadMessageList,
  reset: resetMessageList,
  useParts: useMessageList,
} = lateParts(() => importMessageList());
