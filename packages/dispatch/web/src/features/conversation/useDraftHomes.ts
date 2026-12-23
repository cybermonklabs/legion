import { type ClipboardEvent, type DragEvent, useEffect, useRef, useState } from "react";

import type { ArtifactOwner } from "../../api/client";
import { type DraftUpload, useDraftUpload } from "../artifacts/ArtifactUpload";
import type { ComposerOwner } from "./composer-model";
import { artifactOwnerOf, ownerWords } from "./send-request";

export interface DraftHomes {
  readonly carry: (from: ArtifactOwner | undefined) => void;
  readonly drop: ((event: DragEvent<HTMLTextAreaElement>) => void) | undefined;
  readonly landedElsewhere: readonly { readonly key: string; readonly text: string }[];
  readonly paste: ((event: ClipboardEvent<HTMLTextAreaElement>) => void) | undefined;
  readonly pastedElsewhere: string | undefined;
  readonly upload: DraftUpload<number>;
  readonly uploadOwner: ArtifactOwner | undefined;
}

function ownerKey(owner: ArtifactOwner): string;
function ownerKey(owner: ArtifactOwner | undefined): string | undefined;
function ownerKey(owner: ArtifactOwner | undefined): string | undefined {
  return owner === undefined ? undefined : JSON.stringify(owner);
}

function pastedElsewhere(owner: ArtifactOwner): string {
  return `This file was pasted ${ownerWords(owner, "for")}. Go back to it to try the upload again.`;
}

function landedFor(owner: ArtifactOwner, files: number): string {
  return files === 1
    ? `The file pasted ${ownerWords(owner, "for")} is uploaded. ` +
        "Its reference joins the message when you go back to it."
    : `The ${files} files pasted ${ownerWords(owner, "for")} are uploaded. ` +
        "Their references join the message when you go back to it.";
}

export function useDraftHomes(
  owner: ComposerOwner,
  editing: boolean,
  appendToField: (texts: readonly string[]) => void
): DraftHomes {
  const [draftHomes, setDraftHomes] = useState<ReadonlyMap<number, ArtifactOwner>>(() => new Map());
  const nextDraft = useRef(0);
  const [uploadedFiles, setUploadedFiles] = useState<
    readonly { readonly draft: number; readonly text: string }[]
  >([]);
  const upload = useDraftUpload((text: string, draft: number) =>
    setUploadedFiles((current) => [...current, { draft, text }])
  );
  const uploadOwner = editing ? undefined : artifactOwnerOf(owner);
  const uploadKey = ownerKey(uploadOwner);
  const draftAt = (pastedFor: ArtifactOwner): number => {
    const key = ownerKey(pastedFor);
    for (const [draft, home] of draftHomes) {
      if (ownerKey(home) === key) return draft;
    }
    const draft = nextDraft.current;
    nextDraft.current += 1;
    setDraftHomes((current) => new Map(current).set(draft, pastedFor));
    return draft;
  };
  useEffect(() => {
    const here = uploadedFiles.filter((file) => ownerKey(draftHomes.get(file.draft)) === uploadKey);
    if (here.length === 0) return;
    setUploadedFiles((current) => current.filter((file) => !here.includes(file)));
    appendToField(here.map((file) => file.text));
  }, [appendToField, draftHomes, uploadedFiles, uploadKey]);
  const landed = new Map<string, { owner: ArtifactOwner; files: number }>();
  for (const file of uploadedFiles) {
    const home = draftHomes.get(file.draft);
    if (home === undefined) continue;
    const key = ownerKey(home);
    if (key === uploadKey) continue;
    landed.set(key, { files: (landed.get(key)?.files ?? 0) + 1, owner: home });
  }
  const refusedHome =
    upload.isError && upload.refusedDraft !== undefined
      ? draftHomes.get(upload.refusedDraft)
      : undefined;
  return {
    carry: (from) => {
      const left = ownerKey(from);
      const to = uploadOwner;
      if (left === undefined || to === undefined || left === uploadKey) return;
      setDraftHomes((current) =>
        [...current.values()].some((home) => ownerKey(home) === left)
          ? new Map(
              [...current].map(
                ([draft, home]) => [draft, ownerKey(home) === left ? to : home] as const
              )
            )
          : current
      );
    },
    drop:
      uploadOwner === undefined
        ? undefined
        : (event) => {
            if (event.dataTransfer.files.length === 0) return;
            upload.drop(event, uploadOwner, draftAt(uploadOwner));
          },
    landedElsewhere: [...landed].map(([key, { files, owner: pastedFor }]) => ({
      key,
      text: landedFor(pastedFor, files),
    })),
    paste:
      uploadOwner === undefined
        ? undefined
        : (event) => {
            if (event.clipboardData.files.length === 0) return;
            upload.paste(event, uploadOwner, draftAt(uploadOwner));
          },
    pastedElsewhere:
      refusedHome !== undefined && ownerKey(refusedHome) !== uploadKey
        ? pastedElsewhere(refusedHome)
        : undefined,
    upload,
    uploadOwner,
  };
}
