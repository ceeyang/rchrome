package main

import (
	"fmt"
	"net"
	"testing"
)

func TestParseDevicePorts(t *testing.T) {
	in := "d61be672 tcp:15555 tcp:5555\nK5J0220707004380 tcp:15556 tcp:5555\nd61be672 tcp:27183 localabstract:scrcpy\nother tcp:16000 tcp:5555\n192.168.1.5:5555 tcp:15557 tcp:5555\n"
	got := parseDevicePorts(in)
	if len(got) != 3 {
		t.Fatalf("got %d devices, want 3: %+v", len(got), got)
	}
	if got[0].Serial != "d61be672" || got[0].Port != 15555 || got[1].Port != 15556 || got[2].Port != 15557 {
		t.Fatalf("unexpected parse: %+v", got)
	}
}

func TestAdbHostQuery(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	const payload = "serialA tcp:15555 tcp:5555\n"
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 4+len("host:list-forward"))
		if _, err := readFullConn(c, buf); err != nil {
			return
		}
		if string(buf) != "0011host:list-forward" {
			_, _ = fmt.Fprintf(c, "FAIL%04x%s", len("bad request"), "bad request")
			return
		}
		_, _ = fmt.Fprintf(c, "OKAY%04x%s", len(payload), payload)
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	out, err := adbHostQuery(c, "host:list-forward")
	if err != nil {
		t.Fatal(err)
	}
	if out != payload {
		t.Fatalf("payload %q", out)
	}
	devs := parseDevicePorts(out)
	if len(devs) != 1 || devs[0].Port != 15555 {
		t.Fatalf("devices %+v", devs)
	}
}

func TestAdbHostQueryFail(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 64)
		_, _ = c.Read(buf)
		_, _ = fmt.Fprintf(c, "FAIL%04x%s", len("unknown host service"), "unknown host service")
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := adbHostQuery(c, "host:nope"); err == nil {
		t.Fatal("expected error on FAIL status")
	}
}

func TestAdbStateOf(t *testing.T) {
	out := "List of devices attached\n127.0.0.1:15555\tunauthorized\nabc\tdevice\n"
	if s := adbStateOf(out, "127.0.0.1:15555"); s != "unauthorized" {
		t.Fatalf("state %q", s)
	}
	if s := adbStateOf(out, "missing"); s != "" {
		t.Fatalf("state %q", s)
	}
}

func readFullConn(c net.Conn, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		k, err := c.Read(buf[n:])
		n += k
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
