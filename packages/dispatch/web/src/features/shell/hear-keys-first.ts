import { held, holdKeysOfALostText } from "./typing-hold";

holdKeysOfALostText();

if (held()) {
  void import("../doc/lost-document-line").then(
    ({ drawLostDocumentLine }) => drawLostDocumentLine(),
    () => undefined
  );
}
