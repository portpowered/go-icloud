package icloud

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
)

var (
	errNoteBodySize     = errors.New("note document exceeds the supported size")
	errNoteBodyEncoding = errors.New("invalid UTF-8 in note body")
	errNoteBodyField    = errors.New("required note document field is missing")
)

const maxNoteBodyBytes = 256 * 1024
const versionDataField = 3

func decodeNoteBody(data []byte) (string, error) {
	var (
		reader io.ReadCloser
		err    error
	)

	if bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		reader, err = gzip.NewReader(bytes.NewReader(data))
	} else {
		reader, err = zlib.NewReader(bytes.NewReader(data))
	}

	if err != nil {
		return "", fmt.Errorf("open note body: %w", err)
	}

	defer func() { _ = reader.Close() }()

	document, err := io.ReadAll(io.LimitReader(reader, maxNoteBodyBytes+1))
	if err != nil {
		return "", fmt.Errorf("read note body: %w", err)
	}

	if len(document) > maxNoteBodyBytes {
		return "", errNoteBodySize
	}

	// Document.version (2) is repeated. The last Version.data (3) holds
	// the topotext message, whose field 2 is the plain-text string.
	version, err := lastNoteBytes(document, 2)
	if err != nil {
		return "", err
	}

	textMessage, err := lastNoteBytes(version, versionDataField)
	if err != nil {
		return "", err
	}

	text, err := lastNoteBytes(textMessage, 2)
	if err != nil {
		return "", err
	}

	if !utf8.Valid(text) {
		return "", errNoteBodyEncoding
	}

	return string(text), nil
}

func lastNoteBytes(message []byte, number protowire.Number) ([]byte, error) {
	var result []byte

	found := false

	for len(message) != 0 {
		field, kind, tagSize := protowire.ConsumeTag(message)
		if tagSize < 0 {
			return nil, fmt.Errorf("read note document tag: %w", protowire.ParseError(tagSize))
		}

		message = message[tagSize:]

		size := protowire.ConsumeFieldValue(field, kind, message)
		if size < 0 {
			return nil, fmt.Errorf("read note document field: %w", protowire.ParseError(size))
		}

		if field == number && kind == protowire.BytesType {
			result, _ = protowire.ConsumeBytes(message)
			found = true
		}

		message = message[size:]
	}

	if !found {
		return nil, errNoteBodyField
	}

	return result, nil
}
