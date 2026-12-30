// Package apktest makes the smallest files that pass for an APK of a release, for the tests.
package apktest

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
)

// APK is an archive that holds nothing but the manifest of the release with the number code.
func APK(code uint32) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, _ := z.Create("AndroidManifest.xml")
	_, _ = w.Write(Manifest(code))
	_ = z.Close()
	return buf.Bytes()
}

// Manifest is a compiled AndroidManifest.xml reduced to what matters: no strings, the attribute names'
// resource numbers, a namespace, and <manifest> with a name-like attribute and android:versionCode.
func Manifest(code uint32) []byte {
	le := binary.LittleEndian
	chunk := func(kind, header uint16, body ...uint32) []byte {
		b := make([]byte, 8, 8+4*len(body))
		le.PutUint16(b, kind)
		le.PutUint16(b[2:], header)
		for _, v := range body {
			b = le.AppendUint32(b, v)
		}
		le.PutUint32(b[4:], uint32(len(b)))
		return b
	}
	none := uint32(0xFFFFFFFF)
	attr := func(name, kind, value uint32) []uint32 { // namespace, name, raw value, size 8 | zero | type, value
		return []uint32{none, name, none, 8 | kind<<24, value}
	}
	element := []uint32{1, none, none, 0, 20 | 20<<16, 2 /* attributes */, 0} // line, comment, ns, name, start|size, count|id, class|style
	element = append(element, attr(0, 0x03, 7)...)
	element = append(element, attr(1, 0x10, code)...)
	var body []byte
	body = append(body, chunk(0x0001, 28, 0, 0, 0, 0, 0)...)         // no strings
	body = append(body, chunk(0x0180, 8, 0x01010003, 0x0101021b)...) // what the two names are
	body = append(body, chunk(0x0100, 16, 1, none, none, none)...)   // a namespace starts
	body = append(body, chunk(0x0102, 16, element...)...)
	file := chunk(0x0003, 8)
	le.PutUint32(file[4:], uint32(8+len(body)))
	return append(file, body...)
}
