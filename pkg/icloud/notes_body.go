package icloud

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
)

const maxNoteBodyBytes = 256 * 1024

func decodeNoteBody(data []byte) (string, error) {
	var reader io.ReadCloser
	var err error
	if bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		reader, err = gzip.NewReader(bytes.NewReader(data))
	} else {
		reader, err = zlib.NewReader(bytes.NewReader(data))
	}
	if err != nil {
		return "", err
	}
	defer reader.Close()
	document, err := io.ReadAll(io.LimitReader(reader, maxNoteBodyBytes+1))
	if err != nil {
		return "", err
	}
	if len(document) > maxNoteBodyBytes {
		return "", errors.New("note document exceeds the supported size")
	}

	// Document.version (2) is repeated. The last Version.data (3) holds
	// the topotext message, whose field 2 is the plain-text string.
	version, err := lastNoteBytes(document, 2)
	if err != nil {
		return "", err
	}
	textMessage, err := lastNoteBytes(version, 3)
	if err != nil {
		return "", err
	}
	text, err := lastNoteBytes(textMessage, 2)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(text) {
		return "", errors.New("invalid UTF-8 in note body")
	}
	return string(text), nil
}

func lastNoteBytes(message []byte, number protowire.Number) ([]byte, error) {
	var result []byte
	found := false
	for len(message) != 0 {
		field, kind, tagSize := protowire.ConsumeTag(message)
		if tagSize < 0 {
			return nil, protowire.ParseError(tagSize)
		}
		message = message[tagSize:]
		size := protowire.ConsumeFieldValue(field, kind, message)
		if size < 0 {
			return nil, protowire.ParseError(size)
		}
		if field == number && kind == protowire.BytesType {
			result, _ = protowire.ConsumeBytes(message)
			found = true
		}
		message = message[size:]
	}
	if !found {
		return nil, errors.New("required note document field is missing")
	}
	return result, nil
}
