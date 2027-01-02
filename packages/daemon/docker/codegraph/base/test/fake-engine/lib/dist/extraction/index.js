"use strict";
// CodeGraph 1.6.4's exported scanDirectory and hashContent, reduced to what codegraph-base's rows need: the file set is
// git's tracked and untracked files with a source extension, outside CodeGraph's own directories.
Object.defineProperty(exports, "__esModule", { value: true });
const childProcess = require("child_process");
const crypto = require("crypto");
const fs = require("fs");
const path = require("path");
const SOURCE = /\.(js|mjs|ts|py|go|md)$/;
function hashContent(content) {
    return crypto.createHash("sha256").update(content).digest("hex");
}
function listed(rootDir, args) {
    const out = childProcess.execFileSync("git", ["-C", rootDir, "ls-files", "-z", ...args], { encoding: "utf8" });
    return out.split("\0").filter(Boolean);
}
function scanDirectory(rootDir) {
    const files = new Set([...listed(rootDir, []), ...listed(rootDir, ["-o", "--exclude-standard"])]);
    return [...files]
        .filter((file) => SOURCE.test(file) && !file.split("/").some((part) => part.startsWith(".codegraph")))
        .filter((file) => {
        try {
            return fs.lstatSync(path.join(rootDir, file)).isFile();
        }
        catch {
            return false;
        }
    })
        .sort();
}
exports.hashContent = hashContent;
exports.scanDirectory = scanDirectory;
