import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { Version } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import {
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { DocumentName, VersionControl } from "./ApprovalDocumentPicks";
import { DOCUMENT_NAME } from "./ApprovalRequestReview";

export interface DocumentLineFacts {
  readonly createdAt: string | undefined;
  readonly name: string;
  readonly named: number | undefined;
  readonly onPickVersion: (version: number) => void;
  readonly route: string | undefined;
  readonly version: number;
  readonly versions: readonly Version[];
}

export function DocumentLine({
  createdAt,
  name,
  named,
  onPickVersion,
  route,
  version,
  versions,
}: DocumentLineFacts): ReactNode {
  const reading = versions.length === 0;
  const picks = reading ? version > 1 : versions.length > 1;
  const title = (
    <>
      <DocumentName name={name} />
      {picks ? null : <span className="shrink-0 whitespace-pre">{` v${version}`}</span>}
    </>
  );
  return (
    <p
      className={`flex min-h-9 min-w-0 flex-1 flex-wrap items-center gap-1 text-xs md:min-h-7 touch-floor:min-h-11 ${textMutedOnSurface}`}
      data-approval-document-line=""
    >
      {route === undefined ? (
        <span className={`${DOCUMENT_NAME} ${textSecondaryOnSurface}`}>{title}</span>
      ) : (
        <Link className={`${DOCUMENT_NAME} underline ${linkText} ${linkHoverText}`} to={route}>
          {title}
        </Link>
      )}
      {picks ? (
        <VersionControl
          className=""
          held={reading}
          named={named}
          onPick={onPickVersion}
          shown={version}
          versions={versions}
        />
      ) : null}
      {createdAt === undefined ? null : (
        <span>
          {"· "}
          <Timestamp at={createdAt} />
        </span>
      )}
    </p>
  );
}
