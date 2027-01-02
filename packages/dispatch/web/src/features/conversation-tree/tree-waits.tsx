import type { ComponentType, ReactNode } from "react";

import type { IssueLoadingProps } from "../issue-page/frame-places";

export type TreeLoading = ComponentType<IssueLoadingProps>;

export function TreeWaits({ Loading }: { readonly Loading: TreeLoading | undefined }): ReactNode {
  return Loading === undefined ? null : <Loading contents part="tab" />;
}
