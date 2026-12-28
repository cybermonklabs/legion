import {buildChromiumNetlinkLibrary, removeChromiumNetlinkLibrary} from "./chromium-network";
export default async function setup() { buildChromiumNetlinkLibrary(); return async () => removeChromiumNetlinkLibrary(); }
