import { watchNativeModules } from "@legion/envoy-client/test/native-modules"

watchNativeModules((module) => {
  process.stderr.write(`native module ${module}\n`)
})
