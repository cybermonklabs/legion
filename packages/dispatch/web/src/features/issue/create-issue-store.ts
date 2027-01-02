import { lateParts } from "../../components/late-parts";
import { importCreateIssue } from "./create-issue-loader";

export const {
  load: loadCreateIssue,
  reset: resetCreateIssue,
  useParts: useCreateIssue,
} = lateParts(() => importCreateIssue());
