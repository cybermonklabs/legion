import type { ReactNode } from "react";

import { useAgentText } from "../refs/AgentName";
import { DeletedBody } from "../refs/PostMarks";
import type { PostDeletion } from "../refs/post-marks";
import { authorText, pageChrome } from "./page-text-marks";

export function DeletedLine({ deleted }: { deleted: PostDeletion }): ReactNode {
  const agentText = useAgentText(deleted.by);
  return (
    <DeletedBody
      {...(deleted.by === null ? {} : { actorName: agentText.author(deleted.by) })}
      deleted={deleted}
      marks={{ own: pageChrome, theirs: authorText }}
    />
  );
}
