"use strict";
// CodeGraph 1.6.4's file-limits.js interface: files over MAX_SOURCE_FILE_SIZE_BYTES hash as a stamp of their size.
Object.defineProperty(exports, "__esModule", { value: true });
const fs = require("fs");
exports.MAX_SOURCE_FILE_SIZE_BYTES = 1024 * 1024;
function oversizeStamp(size) {
    return `codegraph:oversize:${size}`;
}
function readBoundedSourceSync(file) {
    const stats = fs.statSync(file);
    if (!stats.isFile())
        throw new Error(`not a regular file: ${file}`);
    if (stats.size > exports.MAX_SOURCE_FILE_SIZE_BYTES)
        return { stats, bytes: null };
    return { stats, bytes: fs.readFileSync(file) };
}
exports.oversizeStamp = oversizeStamp;
exports.readBoundedSourceSync = readBoundedSourceSync;
