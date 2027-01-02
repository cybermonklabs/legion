package main

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
)

func main() {
	if err := writeReceipt(os.Stdout, os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func writeReceipt(output io.Writer, input io.Reader) error {
	archive := zip.NewWriter(output)
	receipt, err := archive.Create("worker-reservation.json")
	if err != nil {
		return err
	}
	if _, err := io.Copy(receipt, input); err != nil {
		return err
	}
	return archive.Close()
}
