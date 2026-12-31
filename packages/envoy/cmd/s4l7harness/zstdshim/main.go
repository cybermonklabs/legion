// Command zstd stands in for the zstd CLI in the s4 tester's pods, which have no zstd binary. It
// takes the arguments the builder gives (-q, -<level>, -T<n>, -c, and -d to decompress) and
// writes standard zstd frames with github.com/klauspost/compress/zstd. Tester scratch only.
package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

func main() {
	level, decompress := 3, false
	for _, arg := range os.Args[1:] {
		switch {
		case arg == "-q" || arg == "-c" || strings.HasPrefix(arg, "-T"):
		case arg == "-d":
			decompress = true
		case len(arg) > 1 && arg[0] == '-':
			n, err := strconv.Atoi(arg[1:])
			if err != nil {
				fmt.Fprintf(os.Stderr, "zstd shim: unsupported argument %q\n", arg)
				os.Exit(2)
			}
			level = n
		default:
			fmt.Fprintf(os.Stderr, "zstd shim: unsupported argument %q\n", arg)
			os.Exit(2)
		}
	}
	if decompress {
		dec, err := zstd.NewReader(os.Stdin)
		if err == nil {
			_, err = io.Copy(os.Stdout, dec)
			dec.Close()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "zstd shim:", err)
			os.Exit(1)
		}
		return
	}
	enc, err := zstd.NewWriter(os.Stdout, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(level)))
	if err == nil {
		_, err = io.Copy(enc, os.Stdin)
		if closeErr := enc.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "zstd shim:", err)
		os.Exit(1)
	}
}
