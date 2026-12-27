import {
  getDocument,
  type PDFDocumentLoadingTask,
  type PDFDocumentProxy,
  type PDFPageProxy,
  PDFWorker,
  type RenderTask,
  TextLayer,
} from "pdfjs-dist";
import { type ReactNode, useCallback, useEffect, useRef, useState } from "react";

import type { Artifact, Version } from "../../api/types";
import { borderDefault } from "../../theme/shell-classes";
import { FileLine } from "./FileLine";
import { loading, unreadablePdf } from "./file-words";
import { readFailedLine, useFileBytes } from "./useFileBytes";
import "./pdf-text-layer.css";

const PDF_WORKER_TEARDOWN_GRACE_MS = 1_000;

export function PdfView({ artifact, version }: { artifact: Artifact; version: Version }): ReactNode {
  const bytes = useFileBytes(artifact, version, { enabled: true });
  const blob = bytes.data?.blob;
  if (bytes.isError) return <FileLine failed words={readFailedLine(bytes.error)} />;
  if (blob === undefined) return <FileLine words={loading(artifact.name)} />;
  return <PdfDocument blob={blob} name={artifact.name} />;
}

function PdfDocument({ blob, name }: { blob: Blob; name: string }): ReactNode {
  // A refetch can return a new Blob for the same immutable file version.
  const [documentBytes] = useState(blob);
  const [document, setDocument] = useState<PDFDocumentProxy>();
  const [failed, setFailed] = useState(false);
  const [drawn, setDrawn] = useState(false);
  const [width, setWidth] = useState(0);
  const box = useRef<HTMLDivElement>(null);
  const onDrawn = useCallback(() => setDrawn(true), []);
  const onFailed = useCallback(() => setFailed(true), []);

  useEffect(() => {
    let active = true;
    let release = () => {};
    void documentBytes
      .arrayBuffer()
      .then((buffer) => {
        if (!active) return;
        const port = new Worker(new URL("./pdf-reader.worker.ts", import.meta.url), {
          type: "module",
        });
        let worker: PDFWorker | undefined;
        let task: PDFDocumentLoadingTask | undefined;
        let closed = false;
        let releasing = false;
        const close = () => {
          if (closed) return;
          closed = true;
          port.removeEventListener("error", workerFailed);
          port.removeEventListener("messageerror", workerFailed);
          worker?.destroy();
          port.terminate();
        };
        const workerFailed = () => {
          release();
          if (active) setFailed(true);
        };
        release = () => {
          if (releasing) return;
          releasing = true;
          if (task === undefined) {
            close();
            return;
          }
          const deadline = window.setTimeout(close, PDF_WORKER_TEARDOWN_GRACE_MS);
          const finish = () => {
            window.clearTimeout(deadline);
            close();
          };
          void task.destroy().then(finish, finish);
        };
        port.addEventListener("error", workerFailed);
        port.addEventListener("messageerror", workerFailed);
        worker = PDFWorker.create({ port });
        task = getDocument({
          data: new Uint8Array(buffer),
          useSystemFonts: true,
          useWasm: false,
          worker,
        });
        return task.promise.then((value) => {
          if (active && !releasing) setDocument(value);
        });
      })
      .catch(() => {
        release();
        if (active) setFailed(true);
      });
    return () => {
      active = false;
      release();
    };
  }, [documentBytes]);

  useEffect(() => {
    const element = box.current;
    if (failed || element === null) return;
    const observer = new ResizeObserver((entries) => {
      const entry = entries[0];
      if (entry !== undefined) setWidth(entry.contentRect.width);
    });
    observer.observe(element);
    return () => observer.disconnect();
  }, [document, failed]);

  if (failed) return <FileLine failed words={unreadablePdf} />;
  if (document === undefined) return <FileLine words={loading(name)} />;
  return (
    <div ref={box} data-pdf-pages="" data-file-view-drawn={drawn ? "" : undefined}>
      {Array.from({ length: document.numPages }, (_, index) => (
        <PdfPage key={index + 1} document={document} number={index + 1} width={width}
          onDrawn={onDrawn} onFailed={onFailed} />
      ))}
    </div>
  );
}

function PdfPage({ document, number, width, onDrawn, onFailed }: {
  document: PDFDocumentProxy; number: number; width: number; onDrawn: () => void; onFailed: () => void;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const text = useRef<HTMLDivElement>(null);
  const pending = useRef<Promise<void>>(Promise.resolve());
  const [page, setPage] = useState<PDFPageProxy>();
  const [near, setNear] = useState(false);

  useEffect(() => {
    let active = true;
    void document.getPage(number).then((value) => { if (active) setPage(value); })
      .catch(() => { if (active) onFailed(); });
    return () => { active = false; };
  }, [document, number, onFailed]);
  useEffect(() => {
    const element = box.current;
    if (element === null) return;
    const observer = new IntersectionObserver((entries) => {
      if (entries.some((entry) => entry.isIntersecting)) setNear(true);
    }, { rootMargin: "100% 0px" });
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  useEffect(() => {
    const surface = canvas.current;
    const layer = text.current;
    if (!near || page === undefined || width <= 0 || surface === null || layer === null) return;
    let active = true;
    let rendering: RenderTask | undefined;
    let textLayer: TextLayer | undefined;
    const run = async () => {
      if (!active) return;
      const unit = page.getViewport({ scale: 1 });
      const viewport = page.getViewport({ scale: width / unit.width });
      const ratio = window.devicePixelRatio || 1;
      surface.width = Math.ceil(viewport.width * ratio);
      surface.height = Math.ceil(viewport.height * ratio);
      surface.style.width = `${viewport.width}px`;
      surface.style.height = `${viewport.height}px`;
      layer.replaceChildren();
      layer.style.setProperty("--total-scale-factor", String(viewport.scale * viewport.userUnit));
      rendering = page.render({ canvas: surface, viewport, transform: [ratio, 0, 0, ratio, 0, 0] });
      textLayer = new TextLayer({ textContentSource: page.streamTextContent(), container: layer, viewport });
      const results = await Promise.allSettled([rendering.promise, textLayer.render()]);
      const failure = results.find((result) => result.status === "rejected");
      if (failure?.status === "rejected") throw failure.reason;
      if (active && number === 1) onDrawn();
    };
    pending.current = pending.current.then(run).catch(() => { if (active) onFailed(); });
    return () => { active = false; rendering?.cancel(); textLayer?.cancel(); };
  }, [near, number, onDrawn, onFailed, page, width]);

  const viewport = page?.getViewport({ scale: 1 });
  const height = viewport === undefined || width <= 0 ? undefined : width * viewport.height / viewport.width;
  return (
    <div ref={box} data-pdf-page={number} className={`relative overflow-hidden border ${borderDefault}`}
      style={{ width: "100%", height }}>
      <canvas ref={canvas} />
      <div ref={text} className="textLayer" />
    </div>
  );
}
