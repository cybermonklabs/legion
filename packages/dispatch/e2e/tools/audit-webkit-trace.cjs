#!/usr/bin/env node
// Reads strace's per-process files from one synthetic browser run.
const fs = require("node:fs");
const path = require("node:path");

const directory = process.argv[2];
if (!directory) throw new Error("pass the trace directory");
const traces = new Map();
for (const name of fs.readdirSync(directory)) {
  const match = /^browser-trace\.(\d+)$/.exec(name);
  if (match) traces.set(Number(match[1]), fs.readFileSync(path.join(directory, name), "utf8"));
}
if (traces.size === 0) throw new Error("no process trace files were found");
const roots = [...traces].filter(([, text]) => /execve\("[^"\n]*\/MiniBrowser\.real"/.test(text));
if (roots.length !== 1) throw new Error(`expected one MiniBrowser process, found ${roots.length}`);
const root = roots[0][0];
const descendants = new Set([root]);
const pending = [root];
while (pending.length > 0) {
  const pid = pending.pop();
  let text = traces.get(pid);
  if (text === undefined) throw new Error(`missing trace for child ${pid}`);
  if (pid === root) text = text.slice(text.search(/execve\("[^"\n]*\/MiniBrowser\.real"/));
  for (const line of text.split("\n")) {
    const match = /(?:\b(?:clone|clone3|fork|vfork)\(|<\.\.\. (?:clone|clone3|fork|vfork) resumed>).*?=\s*(\d+)\s*$/.exec(line);
    if (!match) continue;
    const child = Number(match[1]);
    if (!descendants.has(child)) { descendants.add(child); pending.push(child); }
  }
}
const texts = [...descendants].map((pid) => traces.get(pid));
if (!texts.some((text) => /execve\("[^"\n]*\/gst-plugin-scanner"/.test(text))) throw new Error("no plugin scanner was traced");
if (!texts.some((text) => /execve\("[^"\n]*\/WPEWebProcess"/.test(text))) throw new Error("no WebKit web process was traced");
const allowed = /^lib(?:c|m|dl|pthread|rt|resolv|util|nss_[a-z0-9_]+)\.so(?:\..*)?$/;
const host = new Set();
let opens = 0;
for (const text of texts) {
  let pendingOpen;
  for (const line of text.split("\n")) {
    const start = /\b(open|openat|openat2)\([^\n]*"(\/(?:usr\/)?lib(?:64)?\/[^"\n]+\.so(?:\.[^"\n]*)?)"/.exec(line);
    if (start) {
      if (line.includes("<unfinished ...>")) {
        if (pendingOpen) throw new Error("overlapping host-library opens in a process trace");
        pendingOpen = { method: start[1], name: start[2] };
        continue;
      }
      if (/\)\s*=\s*\d+\s*$/.test(line)) {
        opens += 1;
        if (!allowed.test(path.basename(start[2]))) host.add(start[2]);
      }
      continue;
    }
    const resumed = /<\.\.\. (open|openat|openat2) resumed>.*?=\s*(-?\d+)/.exec(line);
    if (resumed && pendingOpen) {
      if (resumed[1] !== pendingOpen.method) throw new Error("mismatched resumed host-library open");
      if (Number(resumed[2]) >= 0) {
        opens += 1;
        if (!allowed.test(path.basename(pendingOpen.name))) host.add(pendingOpen.name);
      }
      pendingOpen = undefined;
    }
  }
  if (pendingOpen) throw new Error("unfinished host-library open has no observed result");
}
if (opens === 0) throw new Error("no successful host library opens were observable");
console.log(`webkit_processes=${descendants.size} host_library_opens=${opens}`);
for (const name of [...host].sort()) console.log(`HOST_FALLBACK=${name}`);
if (host.size) process.exitCode = 1;
else console.log("NO_NON_GLIBC_HOST_LIBRARY_OPEN");
