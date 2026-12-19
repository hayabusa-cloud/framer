# framer

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/framer.svg)](https://pkg.go.dev/code.hybscloud.com/framer)
[![Benchmarks](https://github.com/hayabusa-cloud/framer/actions/workflows/benchmarks.yml/badge.svg)](https://github.com/hayabusa-cloud/framer/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/framer/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/framer)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Délimitation des messages sur les flux d’octets et les transports par paquets en Go.

[English](README.md) | [简体中文](README.zh-CN.md) | [Español](README.es.md) | [日本語](README.ja.md) | **Français**

## Vue d’ensemble

`framer` est un paquet Go qui préserve les limites des messages lors des lectures et des écritures avec `io.Reader` et `io.Writer`.

Si vous envoyez `"ping"` puis `"ok"` sur une connexion TCP, le destinataire peut lire d’abord `"pi"`, puis `"ngok"`. TCP conserve l’ordre des octets, mais seule l’application sait où se termine chaque message.

Sur un flux, `framer` fait précéder chaque message de la longueur de ses données. Ce préfixe et les données utiles forment une *trame*. Le lecteur peut ainsi s’arrêter à la fin de `"ping"` et laisser `"ok"` pour la lecture suivante. En cas d’interruption au milieu d’une trame, la position de reprise est mémorisée aussi bien en lecture qu’en écriture.

Lorsque le transport livre déjà un paquet à la fois, `framer` en conserve les limites sans ajouter de préfixe.

Utilisez [`NewReader` et `NewWriter`](#messages-sur-un-flux) pour recevoir et envoyer des messages entiers. Si votre application dispose déjà des octets reçus, [`Decoder`](#décodage-à-partir-dun-tampon-emprunté) permet de traiter un message par fragments. Avec [`Forwarder`](#relais-de-messages), vous pouvez relayer des messages entre deux transports qui utilisent des formats de trame différents.

## Installation

Go 1.27 ou une version ultérieure est nécessaire.

```sh
go get code.hybscloud.com/framer
```

Depuis la racine du module, exécutez `go test -timeout=120s -run '^Example' -v .` pour essayer les exemples de [reprise](example_test.go) et de [codage et décodage](codec_example_test.go).

## Messages sur un flux

Le mode par défaut, `BinaryStream`, convient à TCP, à TLS sur TCP, aux sockets Unix de type flux et aux tubes. Un `bytes.Buffer` permet d’examiner en mémoire les octets qui seraient transmis.

```go
var wire bytes.Buffer
w := framer.NewWriter(&wire)
for _, msg := range []string{"ping", "ok"} {
	if _, err := w.Write([]byte(msg)); err != nil {
		panic(err)
	}
}
fmt.Printf("%q\n", wire.Bytes())
```

Le tampon contient maintenant `"\x04ping\x02ok"`. Chaque longueur compte uniquement les octets de données utiles. Pour lire les deux messages, prévoyez un tampon assez grand pour le plus long des deux.

```go
r := framer.NewReader(&wire)
buf := make([]byte, 64)
for range 2 {
	n, err := r.Read(buf)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%d %q\n", n, buf[:n])
}
```

Le code affiche `4 "ping"` puis `2 "ok"`. Même avec 64 octets disponibles, chaque lecture réussie s’arrête à la fin d’un message. Un message vide occupe un seul octet de valeur zéro sur le flux et sa lecture renvoie `(0, nil)`.

### Lecture avec un petit tampon

Sur un flux, le lecteur compare la longueur du message à deux valeurs. La limite de lecture fixe la taille maximale des messages acceptés. La longueur de la tranche passée à `Read` détermine combien d’octets elle peut contenir lors de cet appel.

Ici, le tampon a une capacité de huit octets, mais seuls deux sont accessibles au premier appel.

```go
src := strings.NewReader("\x04ping\x02ok")
buf := make([]byte, 2, 8)
r := framer.NewReader(src, framer.WithReadLimit(cap(buf)))

n, err := r.Read(buf)
if err == io.ErrShortBuffer {
	buf = buf[:cap(buf)]
	n, err = r.Read(buf)
}
if err != nil {
	panic(err)
}
fmt.Printf("%d %q\n", n, buf[:n])
```

Le premier appel lit l’en-tête et renvoie `(0, io.ErrShortBuffer)`. Les données utiles restent dans `src` et le lecteur garde la longueur en mémoire. En élargissant la tranche puis en réutilisant le même lecteur, le programme affiche `4 "ping"` et laisse la trame suivante intacte.

Avec `WithReadLimit(3)`, le premier appel renverrait `ErrTooLong`. Agrandir le tampon ne change pas cette limite.

### Lecture et écriture indépendantes

Pour pouvoir écrire pendant la suspension d’une lecture, créez deux instances distinctes avec `NewReader(conn)` et `NewWriter(conn)`. Chaque sens de transmission conserve ainsi sa propre position.

Dans [l’exemple de communication par tube](examples/pipe_test.go), un côté de `net.Pipe` sert à la lecture et l’autre à l’écriture. Pour alterner requêtes et réponses, [l’exemple d’écho](examples/tcp_test.go) utilise `NewReadWriter`. Les deux sens partagent l’état de la trame. Terminez donc chaque opération avant de changer de sens. Les deux extrémités synchrones de `NewPipe` partagent également leur état. Accédez à chaque instance de manière séquentielle.

## Reprise sur un flux

Une opération non bloquante peut nécessiter plusieurs appels. Ajoutez d’abord `n` au total, puis examinez `err`. `framer.ErrWouldBlock` et `framer.ErrMore` sont les mêmes signaux que ceux de [`iox`](https://pkg.go.dev/code.hybscloud.com/iox).

| Résultat | Suite à donner |
|---|---|
| `nil` | Le message est complet, même si cet appel n’a transféré aucun octet. |
| `ErrWouldBlock` | Conservez l’état de l’opération et reprenez-la lorsque le transport est prêt. |
| `ErrMore` | Poursuivez la même opération en fonction des données disponibles et du temps imparti. Il faudra peut-être attendre la suite des données. |

### Terminer une lecture

Pour chaque connexion, conservez `r`, le tampon `buf` entier et le compteur cumulé `received`. À chaque tour, la boucle d’événements effectue une tentative et traite le signal renvoyé par ce code.

```go
n, err := r.Read(buf)
received += n
if err != nil {
	return err
}
process(buf[:received])
received = 0
return nil
```

Dans [l’exemple de lecture](example_test.go), les deux premiers appels copient chacun deux octets et renvoient `ErrWouldBlock`. Le troisième renvoie `(0, nil)`. Le message complet se trouve dans `buf[:4]` et vaut `"ping"`. Terminez le traitement de ces octets avant de réutiliser le tampon.

### Une écriture en quatre appels

Pour reprendre une écriture sur un flux, passez le **message entier** à la même instance. Supposons que `msg` contienne `"ping"` et que le transport renvoie `ErrWouldBlock` chaque fois que son tampon de sortie est plein. Voici ce que transmet chaque appel de `w.Write(msg)`.

| Appel | Nouveaux octets transmis | Résultat | Total des octets utiles |
|---|---|---|---|
| 1 | `\x04` | `(0, ErrWouldBlock)` | 0 |
| 2 | `"pi"` | `(2, ErrWouldBlock)` | 2 |
| 3 | `"ng"` | `(2, ErrWouldBlock)` | 4 |
| 4 | Aucun | `(0, nil)` | 4 |

Le premier appel envoie uniquement l’en-tête. L’instance mémorise cette progression, même pour une trame vide. Ici, le quatrième appel termine l’envoi du message sans écrire d’octet supplémentaire.

Conservez le message intact jusqu’à ce que l’appel renvoie `nil`. Seules la longueur et la position servent à la reprise. Une substitution par un autre message de même longueur passerait inaperçue. [Comparez la reprise sur un flux et sur un transport par paquets](agents/retry.md).

## Transports par paquets

Choisissez `Datagram` pour UDP ou les datagrammes Unix et `SeqPacket` pour un adaptateur SCTP ou WebSocket qui traite des messages entiers. L’interface sous-jacente doit préserver les limites d’un paquet à chaque opération. Les deux modes transmettent les données telles quelles.

- Une lecture qui renvoie `(0, nil)` livre un paquet vide. Un résultat de zéro octet accompagné d’une erreur ne livre aucun paquet. Prévoyez assez de place pour le paquet entier, car le transport risque de supprimer les octets en trop.
- Si l’écriture renvoie `ErrWouldBlock` ou `ErrMore` sans avoir écrit d’octet, présentez de nouveau le paquet entier, même s’il est vide. Seul `nil` confirme l’écriture d’un paquet vide.
- Avec l’un ou l’autre signal, `n == len(p) && n > 0` signifie que le paquet a été accepté en entier. Passez au suivant dès que le transport est prêt. Une écriture partielle renvoie `io.ErrShortWrite`. Envoyer le reste créerait un second paquet.

Avec `WithReadLimit(4)`, un tampon de quatre octets peut masquer la perte d’un cinquième octet. Si le transport indique le nombre d’octets copiés, passez à `Read` un tampon de cinq octets. Si l’appel renvoie `(5, ErrTooLong)`, écartez le paquet. La lecture suivante porte sur un nouveau paquet.

## Décodage à partir d’un tampon emprunté

Si vous disposez déjà des octets du flux, utilisez `Decoder`. Chaque appel renvoie au plus un `Chunk` et s’arrête à la fin du message en cours. Le nombre d’octets consommés `n` comprend l’en-tête et les données utiles. Avancez de `n` octets même si le fragment contient moins de données. La boucle affiche le nombre d’octets consommés, les données utiles, `Begin` et `End` à chaque appel.

```go
var d framer.Decoder
for _, input := range [][]byte{{4, 'p', 'i'}, {'n', 'g', 2, 'o', 'k'}} {
	for len(input) > 0 {
		n, chunk, err := d.Decode(input)
		input = input[n:]
		fmt.Printf("%d %q %t %t\n", n, chunk.Data, chunk.Begin, chunk.End)
		if err != nil && err != framer.ErrMore {
			panic(err)
		}
	}
}
if err := d.Finish(); err != nil {
	panic(err)
}
```

```text
3 "pi" true false
2 "ng" false true
3 "ok" true true
```

Le premier appel consomme le préfixe de longueur et `"pi"`. Le deuxième consomme uniquement `"ng"` et laisse la trame suivante dans la même tranche d’octets. `Chunk.Length` indique la longueur totale des données utiles du message. `Begin` signale la validation de l’en-tête et `End` accompagné de `nil` marque la fin du message. Les deux indicateurs sont actifs pour un message vide.

- `Chunk.Data` est une vue en lecture seule des données d’entrée. Sa capacité est égale à sa longueur. Gardez les octets d’origine intacts pendant toute la durée d’utilisation de la vue. Le décodeur ne conserve aucune référence au tampon d’entrée. Copiez les données dont vous aurez besoin après sa réutilisation.
- `ErrMore` indique que le décodeur a consommé des octets d’une trame encore incomplète. Un en-tête partiel peut ne produire aucun fragment. Une entrée vide passée à un décodeur actif entraîne le retour de `ErrWouldBlock`. Reprenez le décodage à l’arrivée de nouveaux octets.
- À la fin du flux, une fois tous les octets consommés, appelez `Finish`. Une trame incomplète entraîne le retour de `io.ErrUnexpectedEOF`. Après une fin normale, `Decode` renvoie `io.EOF`. Les erreurs persistent jusqu’à l’appel de `Reset`, qui conserve la configuration. Recommencez sur un nouveau flux ou à une limite de trame connue.

Dans cet exemple, si le flux s’arrête après `"pi"`, le décodeur a déjà livré ces deux octets. L’appel à `Finish` renvoie alors `io.ErrUnexpectedEOF`. Si une modification exige un message entier, attendez `End` pour l’appliquer.

## Format des trames

`BinaryStream` utilise l’en-tête le plus court pour `L` octets de données. Par défaut, les longueurs étendues sont codées en ordre big endian. Les deux extrémités doivent convenir de l’ordre des octets.

| Octets de données | En-tête | Taille |
|---|---|---|
| 0 ≤ L ≤ 253 | `L` | 1 octet |
| 254 ≤ L ≤ 65535 | `0xFE` suivi de `L` sous forme d’entier non signé sur 16 bits | 3 octets |
| 65536 ≤ L < 2⁵⁶ | `0xFF` suivi de `L` sous forme d’entier non signé sur 56 bits | 8 octets |

Pour envoyer l’en-tête et les données à partir de tampons distincts, utilisez `EncodeHeader` qui écrit seulement le préfixe. Avec 300 octets de données, le code affiche `fe012c`.

```go
payload := make([]byte, 300)
var header [framer.MaxHeaderSize]byte
n, err := framer.EncodeHeader(header[:], uint64(len(payload)), nil)
if err != nil {
	panic(err)
}
fmt.Printf("%x\n", header[:n])
```

Envoyez `header[:n]` puis `payload`. Gardez les deux tampons valides jusqu’à ce que les opérations d’E/S aient fini de les utiliser. En cas d’erreur, le tampon de l’en-tête reste intact. `Decode` et `EncodeHeader` ne réalisent aucune E/S, n’allouent rien sur le tas et ne copient pas les données utiles.

Pour vérifier que les deux extrémités utilisent le même ordre des octets, envoyez un message de 300 octets. L’en-tête vaut `fe 01 2c` en big endian et `fe 2c 01` en little endian. Un message court comme `"ping"` a un en-tête d’un seul octet qui ne permet pas de déceler cette différence.

La valeur zéro de `Decoder` utilise l’ordre big endian et la longueur maximale du format, soit 2⁵⁶−1 octets. `NewDecoder(order, limit)` et `EncodeHeader` acceptent uniquement `nil` (big endian), `binary.BigEndian`, `binary.LittleEndian` ou `binary.NativeEndian`. Une limite de zéro sélectionne la longueur maximale du format.

### Un en-tête en deux parties

Passez par fragments la trame contenant 300 octets de données à un `Decoder` initialisé à sa valeur zéro. Faites-la suivre d’une trame vide. Le décodeur peut annoncer la longueur du message avant de recevoir les données utiles.

| Entrée de `Decode` | Octets consommés | Événement | Résultat |
|---|---|---|---|
| `fe 01` | 2 | Aucun | `ErrMore` |
| `2c` | 1 | `Begin`, `Length = 300` | `ErrMore` |
| 300 octets de données suivis de `00` | 300 | `End` | `nil` |
| `00` restant | 1 | `Begin`, `End`, `Length = 0` | `nil` |

Avec `NewDecoder(nil, 256)`, le deuxième appel consomme `2c` et renvoie `ErrTooLong` sans émettre `Begin`. Les données du message rejeté suivent toujours l’en-tête. Si vous réinitialisez le décodeur à cet endroit, il interprétera le premier octet de données comme un nouvel en-tête.

## Relais de messages

Utilisez `NewForwarder(dst, src, ...)` pour lire un message entier et l’écrire au format de la destination. Créez le relais une seule fois.

```go
src := strings.NewReader("\x04ping\x02ok")
var dst bytes.Buffer
fwd := framer.NewForwarder(&dst, src, framer.WithReadTCP(), framer.WithWriteTCP())
```

À chaque tentative, appelez `ForwardOnce` sur le même relais.

```go
n, err := fwd.ForwardOnce()
fmt.Printf("%d %q\n", n, dst.Bytes())
return err
```

Le premier appel affiche `4 "\x04ping"` et renvoie `nil`. Le deuxième ajoute la trame de `"ok"`. L’appel suivant renvoie `io.EOF`. Si l’appel s’interrompt pendant la lecture, `n` compte les octets de données lus pendant cet appel. Dès que l’écriture commence, `n` compte les octets écrits. Additionner les décomptes des deux phases risquerait de compter certains octets deux fois.

Les deux extrémités peuvent utiliser des transports différents. Pour relayer ce flux vers un socket UDP connecté, passez ce socket comme `dst` et remplacez `WithWriteTCP()` par `WithWriteUDP()`. Vous obtenez deux datagrammes distincts contenant `"ping"` et `"ok"`. Passez directement les extrémités du transport au relais pour que lui seul gère les trames.

## Transferts

`NewReader` et `NewWriter` renvoient des interfaces standard de Go. Leurs types concrets implémentent [`io.WriterTo` et `io.ReaderFrom`](https://pkg.go.dev/code.hybscloud.com/framer) pour transférer plusieurs messages. Les deux méthodes considèrent la fin de la source comme un succès. Après l’un ou l’autre signal de contrôle, reprenez la même méthode avec la même source et la même destination.

| Méthode | Données transférées | Décompte par appel |
|---|---|---|
| `Reader.WriteTo(dst)` | Pour un `io.Writer` ordinaire, concatène les données utiles et reprend au premier octet restant à écrire. Une destination de type `*framer.Writer` ou `*framer.ReadWriter` conserve les messages, y compris les messages vides, et applique ses propres règles de reprise. | Octets de données utiles écrits dans `dst` |
| `Writer.ReadFrom(src)` | Chaque lecture non vide de la source produit un message. La taille des lectures détermine les limites des messages, même en sortie par paquets. | Octets de la source acceptés en écriture. Le décompte vaut zéro si l’appel écrit seulement les données déjà en attente. |

Si la source fournit `"pi"` et `"ng"` en deux lectures, `Writer.ReadFrom` produit deux messages. Si ces octets forment un seul message, passez `"ping"` en entier à `Write` ou utilisez `ForwardOnce` si la source fournit déjà des trames.

### Préserver les messages vides avec `io.Copy`

Copiez deux fois les trois mêmes messages, d’abord vers un tampon ordinaire, puis vers une destination qui écrit des trames. Le deuxième message est vide.

```go
const input = "\x04ping\x00\x02ok"
var plain, framed bytes.Buffer

n, err := io.Copy(&plain, framer.NewReader(strings.NewReader(input)))
if err != nil {
	panic(err)
}
fmt.Printf("%d %q\n", n, plain.Bytes())

dst := framer.NewWriter(&framed)
n, err = io.Copy(dst, framer.NewReader(strings.NewReader(input)))
if err != nil {
	panic(err)
}
fmt.Printf("%d %q\n", n, framed.Bytes())
```

```text
6 "pingok"
6 "\x04ping\x00\x02ok"
```

Les deux appels comptent six octets de données utiles. Le premier résultat ne garde aucune trace du message vide. Dans le second, `\x00` marque sa place entre les deux autres trames. Passez `dst` directement. Si une couche intermédiaire masque le type concret `*framer.Writer`, `WriteTo` traite la destination comme un simple flux d’octets.

### Reprendre un transfert

Si un paquet arrive avec des données et une erreur, `WriteTo` et `ForwardOnce` transmettent le paquet accepté avant de signaler l’erreur de la source, même si l’écriture s’interrompt entre-temps. `ReadFrom` procède de même avec les blocs acceptés. Si le dernier paquet arrive avec `io.EOF`, `ForwardOnce` termine le transfert avec succès et signale la fin du flux à l’appel suivant.

`io.Copy` et `iox.CopyPolicy` donnent la priorité à `WriteTo` de la source sur `ReadFrom` de la destination. La méthode retenue se charge de conserver les données en attente. Dans la boucle générique de copie d’octets, le renvoi d’un signal de contrôle après une écriture partielle peut provoquer `iox.ErrNoSeeker` si la source ne permet pas de revenir en arrière. Pour conserver les octets restant à écrire, utilisez `iox.CopyPolicy` dès le départ avec une politique qui renvoie `iox.PolicyRetry` pour les signaux d’écriture.

## Limites et erreurs

`WithReadLimit(n)` fixe une limite en octets pour les données utiles lorsque `n` est positif. Sur un flux, le lecteur vérifie la longueur annoncée avant de lire les données. Pour un paquet, la vérification a lieu après réception. `Read` peut donc renvoyer une valeur de `n` supérieure à la limite avec `ErrTooLong`.

`WriteTo` et `ForwardOnce` utilisent un tampon de 64 Kio par défaut ou de la taille indiquée par la limite configurée. Pour les paquets, un octet supplémentaire permet de détecter un dépassement avant toute écriture. `WriteTo` exclut les octets rejetés de son décompte. `ForwardOnce` peut les inclure dans le nombre d’octets lus.

| Résultat | Signification et suite à donner |
|---|---|
| `io.EOF` / `io.ErrUnexpectedEOF` | Une fin de flux entre deux trames est normale. Si elle survient au milieu de l’en-tête ou des données, la trame est tronquée. |
| `io.ErrShortBuffer` | Sur un flux, rappelez `Read` sur le même lecteur avec un tampon plus grand. Pour `ForwardOnce`, le tampon du relais est trop petit. Fixez sa taille avant la lecture de l’en-tête. |
| `io.ErrShortWrite` | Vérifiez si un paquet a été écrit partiellement, si la longueur du message a changé à la reprise sur un flux ou si le nombre d’octets écrits est invalide. |
| `io.ErrNoProgress` | Une lecture de flux dans un tampon non vide ou une source générique de `ReadFrom` a renvoyé `(0, nil)`. Vérifiez la source avant de réessayer. |
| `ErrTooLong` | Rejetez le message. Il dépasse la limite configurée, la longueur maximale du format ou la limite par défaut de `WriteTo` ou du relais de paquets. |
| `ErrInvalidArgument` | Vérifiez la source ou la destination, l’ordre des octets du codec et la limite du décodeur. |

## Options

`WithProtocol` et `WithByteOrder` s’appliquent aux deux sens. Pour configurer un seul sens, utilisez `WithReadProtocol`, `WithWriteProtocol`, `WithReadByteOrder` ou `WithWriteByteOrder`. La dernière option qui modifie un champ l’emporte.

| Transport | Options de lecture et d’écriture | Mode |
|---|---|---|
| TCP ou flux Unix | `WithReadTCP` / `WithWriteTCP`, `WithReadUnix` / `WithWriteUnix` | `BinaryStream`, big endian |
| Flux local | `WithReadLocal` / `WithWriteLocal` | `BinaryStream`, ordre natif des octets |
| UDP ou socket Unix par paquets | `WithReadUDP` / `WithWriteUDP`, `WithReadUnixPacket` / `WithWriteUnixPacket` | `Datagram` |
| WebSocket ou SCTP | `WithReadWebSocket` / `WithWriteWebSocket`, `WithReadSCTP` / `WithWriteSCTP` | `SeqPacket` |

Avec la politique par défaut, `WithNonblock()`, l’opération renvoie immédiatement `ErrWouldBlock`. Le transport sous-jacent peut toujours bloquer. S’il renvoie `ErrWouldBlock` sans transférer d’octet, `WithBlock()` ou `WithRetryDelay(0)` cède la main avant de réessayer. Un délai positif impose une attente avant le nouvel essai et un délai négatif rend la main immédiatement. Tout octet transféré dispense de cette attente, même si seul l’en-tête a progressé et que le nombre d’octets de données reste nul.

`WriteTo`, `ReadFrom` et `ForwardOnce` réutilisent leurs tampons. Une fois ceux-ci alloués, le traitement de chaque message ne nécessite aucune allocation sur le tas. Le [guide des mesures de performance](BENCHMARKS.md) explique comment mesurer le nombre de messages traités, le débit de données utiles et les allocations.

## Portabilité

Pour échanger des messages entre machines ou les enregistrer dans des fichiers, convenez d’un ordre des octets fixe. Le format big endian par défaut convient aux échanges entre architectures différentes. Réservez `WithReadLocal()` et `WithWriteLocal()` aux cas où les deux extrémités utilisent le même ordre natif des octets.

Le [workflow de CI](.github/workflows/ci.yml) exécute les tests sous Linux, macOS et Windows et effectue une compilation croisée des tests pour d’autres architectures Linux.

## Licence

MIT · [LICENSE](LICENSE)

©2025 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com)
