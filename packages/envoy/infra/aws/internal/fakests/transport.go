package main

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func transportMain(mode string, args []string) {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	if mode == "proof-idle" {
		fmt.Println("proof-idle: ready")
		<-ctx.Done()
		return
	}
	flags := flag.NewFlagSet(mode, flag.ExitOnError)
	listen := flags.String("listen", ":443", "listen address")
	upstream := flags.String("upstream", "", "upstream URL or proxy destination")
	host := flags.String("host", "", "hostname resolved only by the proxy")
	cert := flags.String("cert", "", "TLS certificate file")
	key := flags.String("key", "", "TLS private key file")
	_ = flags.Parse(args)
	if *upstream == "" || flags.NArg() != 0 {
		log.Fatal("an upstream and no positional arguments are required")
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	go func() { <-ctx.Done(); _ = listener.Close() }()
	if mode == "proof-frontdoor" {
		target, err := url.Parse(*upstream)
		if err != nil || target.Host == "" || *cert == "" || *key == "" {
			log.Fatal("a valid upstream URL and certificate/key files are required")
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		server := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second, TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}, TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
				pair, err := tls.LoadX509KeyPair(*cert, *key)
				return &pair, err
			},
		}}
		server.SetKeepAlivesEnabled(false)
		fmt.Println("proof-frontdoor: ready")
		if err := server.Serve(tls.NewListener(listener, server.TLSConfig)); err != nil && ctx.Err() == nil {
			log.Fatal(err)
		}
		return
	}
	if mode != "proof-proxy" || *host == "" {
		log.Fatal("proof-proxy requires --host")
	}
	fmt.Println("proof-proxy: ready")
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() == nil {
				log.Print(err)
			}
			return
		}
		go proxyConnection(ctx, conn, *host, *upstream)
	}
}

func proxyConnection(ctx context.Context, client net.Conn, host, upstream string) {
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(15 * time.Second))
	var greeting [2]byte
	if _, err := io.ReadFull(client, greeting[:]); err != nil || greeting[0] != 5 {
		return
	}
	methods := make([]byte, int(greeting[1]))
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}
	if _, err := client.Write([]byte{5, 0}); err != nil {
		return
	}
	var request [4]byte
	if _, err := io.ReadFull(client, request[:]); err != nil || request[0] != 5 || request[1] != 1 || request[3] != 3 {
		return
	}
	var length [1]byte
	if _, err := io.ReadFull(client, length[:]); err != nil {
		return
	}
	name := make([]byte, int(length[0]))
	if _, err := io.ReadFull(client, name); err != nil {
		return
	}
	var port [2]byte
	if _, err := io.ReadFull(client, port[:]); err != nil {
		return
	}
	if string(name) != host || binary.BigEndian.Uint16(port[:]) != 443 {
		_, _ = client.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	dialer := net.Dialer{Timeout: 10 * time.Second}
	remote, err := dialer.DialContext(ctx, "tcp", upstream)
	if err != nil {
		return
	}
	defer remote.Close()
	fmt.Printf("proof-proxy: CONNECT %s:%s\n", name, strconv.Itoa(int(binary.BigEndian.Uint16(port[:]))))
	if _, err := client.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	_ = client.SetDeadline(time.Time{})
	stop := context.AfterFunc(ctx, func() { _ = client.Close(); _ = remote.Close() })
	defer stop()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(remote, client); _ = remote.Close(); close(done) }()
	_, _ = io.Copy(client, remote)
	_ = client.Close()
	<-done
}

func runTransportMode() bool {
	if len(os.Args) < 2 {
		return false
	}
	switch os.Args[1] {
	case "proof-nats":
		natsProofMain()
		return true
	case "proof-frontdoor", "proof-proxy", "proof-idle":
		transportMain(os.Args[1], os.Args[2:])
		return true
	default:
		return false
	}
}
