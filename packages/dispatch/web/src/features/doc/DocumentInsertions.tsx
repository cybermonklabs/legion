import type { FileInsertion, PendingPicture, RetryPlace } from "@legion/proof-editor";
import type { EditingSession } from "@legion/proof-editor/editing-session";
import {
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import type { ArtifactOwner } from "../../api/client";
import { useTooltips } from "../../components/tooltips";
import { DraftUploadStatus, useDraftUploadWithCounter } from "../artifacts/ArtifactUpload";
import { endedStopped } from "../writes/useKeyedWrite";
import type { EditorHandle } from "./editor";

export function DocumentInsertions({
  editor,
  enabled,
  menus,
  owner,
  session,
}: {
  editor: EditorHandle | undefined;
  enabled: boolean;
  menus: boolean;
  owner: ArtifactOwner;
  session: RefObject<EditingSession | undefined>;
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
      menus,
      receiveFiles(insertions) {
        setFiles((current) => [...current, ...insertions]);
      },
    });
    return () => editor.setInsertHost(null);
  }, [editor, enabled, menus]);

  return files.map(({ file, picture }) => (
    <DocumentFileUpload
      discard={discard}
      editorNow={editorNow}
      file={file}
      key={picture.address}
      owner={owner}
      picture={picture}
      session={session}
    />
  ));
}

function DocumentFileUpload({
  discard,
  editorNow,
  file,
  owner,
  picture,
  session,
}: FileInsertion & {
  discard: (address: string) => void;
  editorNow: RefObject<EditorHandle | undefined>;
  owner: ArtifactOwner;
  session: RefObject<EditingSession | undefined>;
}): ReactNode {
  const sent = useRef(false);
  const answered = useRef(false);
  const letGo = useRef<(() => void) | undefined>(undefined);
  const [refusal, setRefusal] = useState<{ error: unknown; place: RetryPlace | undefined }>();
  const out = useRef(0);
  const [pending, setPending] = useState(0);
  const count = (change: number) => {
    out.current += change;
    setPending(out.current);
  };
  const upload = useDraftUploadWithCounter<PendingPicture>({
    add: count,
    pending,
    settle: (text, { address }) => {
      count(-1);
      if (text !== undefined) {
        editorNow.current?.resolvePendingPicture(address, text);
        answered.current = true;
      } else if (letGo.current !== undefined) {
        editorNow.current?.removePendingPicture(address);
      }
      letGo.current?.();
    },
  });
  const { error, isError, madeUnanswered, take } = upload;
  const stopped = endedStopped(upload);
  const { address } = picture;
  const leave = useEffectEvent(() => {
    if (out.current > 0) letGo.current = session.current?.hold();
    else if (stopped) editorNow.current?.removePendingPicture(address);
  });
  useLayoutEffect(() => {
    letGo.current?.();
    letGo.current = undefined;
    return () => leave();
  }, []);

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

  const onPage = !useTooltips();
  const place = refusal?.place;
  const retry = () => {
    if (stopped) upload.retry();
    else if (place !== undefined) {
      setRefusal({ error, place: undefined });
      if (editorNow.current?.insertPendingPicture(place, picture)) upload.retry();
    }
    if (onPage) editorNow.current?.view.focus();
  };

  return (
    <DraftUploadStatus
      into="the document"
      onPage={onPage}
      offerRetry={stopped || place !== undefined}
      upload={{ ...upload, retry }}
    />
  );
}
