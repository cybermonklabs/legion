import type { ComponentProps, ReactNode } from "react";

import { MarkdownBody } from "./MarkdownBody";
import { MarkdownPreview } from "./MarkdownPreview";
import { DeletedBody } from "./PostMarks";
import type { PostDeletion } from "./post-marks";

export function PostBody({
  deleted,
  surface,
  ...body
}: ComponentProps<typeof MarkdownBody> & { deleted: PostDeletion | null }): ReactNode {
  return deleted === null ? (
    <MarkdownBody {...body} surface={surface} />
  ) : (
    <DeletedBody
      deleted={deleted}
      elementTiming={body.elementTiming}
      onRendered={body.onRendered}
    />
  );
}

export function PostPreview({
  deleted,
  surface,
  ...preview
}: ComponentProps<typeof MarkdownPreview> & { deleted: PostDeletion | null }): ReactNode {
  return deleted === null ? (
    <MarkdownPreview {...preview} surface={surface} />
  ) : (
    <DeletedBody
      className={preview.className}
      deleted={deleted}
      elementTiming={preview.elementTiming}
    />
  );
}
