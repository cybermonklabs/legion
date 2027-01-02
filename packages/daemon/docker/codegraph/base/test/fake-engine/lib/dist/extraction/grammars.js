"use strict";
// CodeGraph 1.6.4 skips an MPEG transport stream that is named .ts: such a file gets no row.
Object.defineProperty(exports, "__esModule", { value: true });
exports.MPEG_TS_SNIFF_BYTES = 376;
function hasMpegTsExtension(filePath) {
    return /\.(ts|mts|cts)$/i.test(filePath);
}
function isMpegTransportStream(bytes) {
    return bytes.length >= 189 && bytes[0] === 0x47 && bytes[188] === 0x47;
}
exports.hasMpegTsExtension = hasMpegTsExtension;
exports.isMpegTransportStream = isMpegTransportStream;
