package eventstorewire

import (
	_ "embed"
	"strings"
)

//go:embed reader/redpanda-connect.yaml
var ReaderConfig []byte

var ReaderNkeyConfig = []byte(readerNkeyForm.Replace(string(ReaderConfig)))

var readerNkeyForm = strings.NewReplacer(
	"            user: \"${LEGION_READER_NATS_USER}\"\n            password: \"${LEGION_READER_NATS_PASSWORD}\"\n",
	"            nkey_file: \"${LEGION_READER_NATS_NKEY_FILE}\"\n",
	"#   LEGION_READER_NATS_USER             the NATS user it reads the durables as\n#   LEGION_READER_NATS_PASSWORD         that user's password (the hub takes the issuer-signed JWT)\n",
	"#   LEGION_READER_NATS_NKEY_FILE        the path of a file holding its NATS user's nkey seed\n",
)
