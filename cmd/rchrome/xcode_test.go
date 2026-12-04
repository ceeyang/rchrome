package main

import (
	"bufio"
	"net"
	"testing"
	"time"
)

func TestXcodeNameFor(t *testing.T) {
	for in, want := range map[string]string{
		"remote-chrome": "remote-xcode", "remote-safari": "remote-xcode",
		"office-chrome": "office-xcode", "office": "office-xcode", "win-browser": "win-xcode",
	} {
		if got := xcodeNameFor(in); got != want {
			t.Errorf("xcodeNameFor(%q) = %q, want %q", in, got, want)
		}
	}
}

// The bridge must splice the connection onto the child's stdin/stdout.
func TestStdioMCPHandlerEchoes(t *testing.T) {
	h := stdioMCPHandler("cat", []string{"cat"}, false, func(string, ...any) {}, nil)
	a, b := net.Pipe()
	done := make(chan struct{})
	go func() { h(b, "test"); close(done) }()
	_ = a.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := a.Write([]byte("{\"jsonrpc\":\"2.0\",\"id\":1}\n")); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(a).ReadString('\n')
	if err != nil || line != "{\"jsonrpc\":\"2.0\",\"id\":1}\n" {
		t.Fatalf("got %q, %v", line, err)
	}
	_ = a.Close()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("handler did not end after the connection closed")
	}
}

func TestStdioMCPHandlerSingleBusy(t *testing.T) {
	h := stdioMCPHandler("cat", []string{"cat"}, true, func(string, ...any) {}, nil)
	a1, b1 := net.Pipe()
	go h(b1, "first")
	defer a1.Close()
	a2, b2 := net.Pipe()
	go h(b2, "second")
	_ = a2.SetDeadline(time.Now().Add(10 * time.Second))
	line, err := bufio.NewReader(a2).ReadString('\n')
	if err != nil || !contains(line, "busy") {
		t.Fatalf("second session should be refused, got %q, %v", line, err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
