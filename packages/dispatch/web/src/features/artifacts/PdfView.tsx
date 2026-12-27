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

const readerUrl = new URL("./pdf-reader.worker.ts", import.meta.url);

export function PdfView({ artifact, version }: { artifact: Artifact; version: Version }): ReactNode {
  const bytes = useFileBytes(artifact, version, { enabled: true });
  const blob = bytes.data?.blob;
  const [document, setDocument] = useState<PDFDocumentProxy>();
  const [failed, setFailed] = useState(false);
  const [drawn, setDrawn] = useState(false);
  const [width, setWidth] = useState(0);
  const box = useRef<HTMLDivElement>(null);
  const onDrawn = useCallback(() => setDrawn(true), []);
  const onFailed = useCallback(() => setFailed(true), []);

  useEffect(() => {
    if (blob === undefined) return;
    let active = true;
    const fail = () => {
      if (active) setFailed(true);
    };
    const port = new Worker(readerUrl, { type: "module" });
    port.addEventListener("error", fail);
    port.addEventListener("messageerror", fail);
    const worker = PDFWorker.create({ port });
    let task: PDFDocumentLoadingTask | undefined;
    void blob
      .arrayBuffer()
      .then((buffer) => {
        if (!active) return;
        task = getDocument({
          data: new Uint8Array(buffer),
          useSystemFonts: true,
          useWasm: false,
          worker,
        });
        return task.promise.then((value) => {
          if (active) setDocument(value);
        });
      })
      .catch(fail);
    return () => {
      active = false;
      if (task !== undefined) void task.destroy();
      worker.destroy();
      port.terminate();
    };
  }, [blob]);

  useEffect(() => {
    const element = box.current;
    if (element === null) return;
    const observer = new ResizeObserver((entries) => {
      const entry = entries[0];
      if (entry !== undefined) setWidth(entry.contentRect.width);
    });
    observer.observe(element);
    return () => observer.disconnect();
  }, [document]);

  if (bytes.isError) return <FileLine failed words={readFailedLine(bytes.error)} />;
  if (failed) return <FileLine failed words={unreadablePdf} />;
  if (document === undefined) return <FileLine words={loading(artifact.name)} />;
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
