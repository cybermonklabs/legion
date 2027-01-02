import { CardHeader } from "@legion/design/compositions";
import type { ReactNode } from "react";

import type { AssignFacts } from "./AssignToMe";
import { type HeadMoreFacts, HeadMoreHung, useHeadMore } from "./head-more";

export function HeadWithMore({
  acts,
  assign,
  ...facts
}: HeadMoreFacts & { readonly acts?: string; readonly assign?: AssignFacts }): ReactNode {
  const { hung, more, note } = useHeadMore({ ...facts, acts, assign });
  return (
    <>
      <CardHeader actions={{ more }} notes={note === undefined ? [] : [note]} />
      <HeadMoreHung hung={hung} />
    </>
  );
}
