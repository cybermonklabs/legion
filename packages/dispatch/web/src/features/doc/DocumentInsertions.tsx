import type { PendingPicture, RetryPlace } from "@legion/proof-editor";
import { type ReactNode, type RefObject, useCallback, useEffect, useRef, useState } from "react";

import type { ArtifactOwner } from "../../api/client";
import { DraftUploadStatus, useDraftUpload } from "../artifacts/ArtifactUpload";
import { endedStopped } from "../writes/useKeyedWrite";
import type { EditorHandle } from "./editor";

interface FileInsertion {
  file: File;
  picture: PendingPicture;
}

/** Hosts the editor's menus and sends each file after the editor inserts its pending picture. */
export function DocumentInsertions({
  editor,
  enabled,
  owner,
}: {
  editor: EditorHandle | undefined;
  enabled: boolean;
  owner: ArtifactOwner;
}): ReactNode {
  const editorNow = useRef(editor);
  editorNow.current = editor;
  const [files, setFiles] = useState<readonly FileInsertion[]>([]);
  const discard = useCallback((address: string) => {
    setFiles((current) => current.filter(({ picture }) => picture.address !== address));
  }, []);

  useEffect(() => {
    if (!enabled || editor === undefined) return;
    editor.setInsertHost({
      receiveFiles(files, pictures) {
        setFiles((current) => [
          ...current,
          ...files.map((file, i) => ({ file, picture: pictures[i] })),
        ]);
      },
    });
    return () => editor.setInsertHost(null);
  }, [editor, enabled]);

  return files.map(({ file, picture }) => (
    <DocumentFileUpload
      discard={discard}
      editorNow={editorNow}
      file={file}
      key={picture.address}
      owner={owner}
      picture={picture}
    />
  ));
}

function DocumentFileUpload({
  discard,
  editorNow,
  file,
  owner,
  picture,
}: FileInsertion & {
  discard: (address: string) => void;
  editorNow: RefObject<EditorHandle | undefined>;
  owner: ArtifactOwner;
}): ReactNode {
  const sent = useRef(false);
  const answered = useRef(false);
  const [refusal, setRefusal] = useState<{ error: unknown; place: RetryPlace | undefined }>();
  const upload = useDraftUpload<PendingPicture>((text, { address }) => {
    editorNow.current?.resolvePendingPicture(address, text);
    answered.current = true;
  });
  const { error, isError, madeUnanswered, pending, take } = upload;
  const stopped = endedStopped(upload);
  const { address } = picture;

  useEffect(() => {
    if (sent.current) return;
    sent.current = true;
    take([file], owner, picture);
  }, [file, owner, picture, take]);

  useEffect(() => {
    if (answered.current && pending === 0) discard(address);
  }, [address, discard, pending]);

  useEffect(() => {
    if (!isError || stopped || refusal?.error === error) return;
    setRefusal({ error, place: editorNow.current?.removePendingPicture(address) });
  }, [address, editorNow, error, isError, refusal, stopped]);

  useEffect(() => {
    if (madeUnanswered !== null) editorNow.current?.removePendingPicture(address);
  }, [address, editorNow, madeUnanswered]);

  const place = refusal?.place;
  const retry = () => {
    if (place === undefined) return;
    setRefusal({ error, place: undefined });
    if (editorNow.current?.insertPendingPicture(place, picture)) upload.retry();
  };

  return (
    <DraftUploadStatus
      into="the document"
      offerRetry={stopped || place !== undefined}
      upload={stopped ? upload : { ...upload, retry }}
    />
  );
}
