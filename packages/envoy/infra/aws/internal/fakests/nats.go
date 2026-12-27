package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
)

func natsProofMain() {
	listener, err := net.Listen("tcp", ":4222")
	if err != nil {
		log.Fatal(err)
	}
	log.Print("proof-nats: ready")
	for {
		client, err := listener.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go natsProofConnection(client)
	}
}

func natsProofConnection(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", "nats:4222")
	if err != nil {
		return
	}
	defer server.Close()
	go func() {
		reader := bufio.NewReader(server)
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				_ = client.Close()
				return
			}
			if bytes.HasPrefix(line, []byte("INFO ")) {
				var info map[string]any
				if json.Unmarshal(bytes.TrimSpace(line[5:]), &info) == nil {
					delete(info, "connect_urls")
					if data, err := json.Marshal(info); err == nil {
						line = append(append([]byte("INFO "), data...), '\r', '\n')
					}
				}
			}
			if _, err := client.Write(line); err != nil {
				_ = client.Close()
				return
			}
		}
	}()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(string(line))
		if len(fields) >= 3 && (fields[0] == "PUB" || fields[0] == "HPUB") {
			total, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil || total < 0 {
				return
			}
			payload := make([]byte, total+2)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
			if fields[1] == "envoy.roles.v1.execute" {
				_ = json.NewEncoder(os.Stdout).Encode(map[string]string{"executorSubject": fields[1], "payload": string(payload[:total])})
			}
			if _, err := server.Write(line); err != nil {
				return
			}
			if _, err := server.Write(payload); err != nil {
				return
			}
			continue
		}
		if _, err := server.Write(line); err != nil {
			return
		}
	}
}
