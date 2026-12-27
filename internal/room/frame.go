package room

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
)

const (
	// Every frame is padded to a multiple of blockSize, so that someone who
	// watches the encrypted traffic cannot tell a short message from a long
	// one, or from the regular "still here" signal.
	blockSize = 512
	maxBody   = 64 << 10
	headLen   = 4
)

var errProtocol = errors.New("the other side sent something unexpected")

// frame is one unit of the chat protocol. T is one of:
//
//	hello    guest to host: Token and Name, asks to come in
//	welcome  host to guest: Name, the guest is let in
//	deny     host to guest: the guest is turned away
//	msg      ID and Text
//	ack      ID of the newest msg that arrived
//	ping     still here
//	bye      the sender is leaving
type frame struct {
	T     string `json:"t"`
	ID    uint64 `json:"id,omitempty"`
	Name  string `json:"name,omitempty"`
	Token []byte `json:"token,omitempty"`
	Text  string `json:"text,omitempty"`
}

func paddedLen(body int) int {
	return (headLen + body + blockSize - 1) / blockSize * blockSize
}

func writeFrame(w io.Writer, f frame) error {
	body, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if len(body) > maxBody {
		return errProtocol
	}
	buf := make([]byte, paddedLen(len(body)))
	binary.BigEndian.PutUint32(buf, uint32(len(body)))
	copy(buf[headLen:], body)
	_, err = w.Write(buf)
	return err
}

func readFrame(r io.Reader) (frame, error) {
	var head [headLen]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return frame{}, err
	}
	n := binary.BigEndian.Uint32(head[:])
	if n == 0 || n > maxBody {
		return frame{}, errProtocol
	}
	buf := make([]byte, paddedLen(int(n))-headLen)
	if _, err := io.ReadFull(r, buf); err != nil {
		return frame{}, err
	}
	var f frame
	if err := json.Unmarshal(buf[:n], &f); err != nil {
		return frame{}, errProtocol
	}
	return f, nil
}
