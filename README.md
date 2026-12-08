# L’MOR API

API Go 1.24 dengan PostgreSQL. Jalankan stack lengkap dari [repo frontend](https://github.com/evans2101/l-mor) melalui `npm run docker:up`.

Untuk menjalankan Go secara terpisah, atur `DATABASE_URL`, `APP_ORIGIN`, dan `LMOR_DATA_KEY` (32 byte dalam hex). Pengaturan opsional meliputi `LISTEN_ADDR` (default :8080), `LMOR_SEED_STOCK` (default 0), serta `LMOR_ADMIN_EMAIL`, `LMOR_ADMIN_PASSWORD` dan `LMOR_ADMIN_TOTP` untuk akun superadmin. Password, kunci data, dan TOTP dapat dibaca melalui alternatif variabel berakhiran `_FILE`. Pertahankan kunci data saat memperbarui stack.

| Metode | Path | Akses |
| --- | --- | --- |
| GET | /api/health | Publik |
| GET | /api/shop/catalog, /api/shop/product?id=…, /api/shop/content | Publik |
| GET | /api/shop/account, /api/shop/basket | Sesi atau tamu |
| POST | /api/shop/register, /api/shop/login, /api/shop/logout, /api/shop/basket, /api/shop/partner | Pelanggan atau tamu |
| GET, POST | /api/shop/orders, /api/shop/checkout | Pelanggan |
| GET | /api/shop/admin-catalog, /api/shop/admin-orders, /api/shop/admin-audit, /api/shop/admin-media, /api/shop/admin-partners, /api/shop/admin-finance | Superadmin |
| POST | /api/shop/product, /api/shop/stock, /api/shop/order, /api/shop/admin-content, /api/shop/partner-status, /api/shop/finance-expense, /api/shop/finance-void, /api/shop/finance-order-cost | Superadmin |
| POST | /api/admin-media | Superadmin, multipart `photo` |
| GET | /api/media/{id} | Publik |

Mutasi browser memakai origin yang sama dengan toko. Checkout mengambil harga dan stok dari PostgreSQL secara transaksional. Status pembayaran dikonfirmasi secara manual. Paket seed hanya dipakai selama setup awal.

Mutasi stok menerima satu varian atau daftar `changes` untuk satu produk. Semua varian diverifikasi terhadap stok sebelumnya dalam transaksi yang sama. Diskon produk berlaku dalam persentase bulat atau nominal rupiah. Checkout menyimpan harga awal, harga setelah diskon dan HPP saat pemesanan. HPP produk dan ringkasan finance dibatasi pada superadmin.

Laporan Finance memakai hari kalender Asia/Jakarta. Rentang `from` dan `to` inklusif dalam format YYYY-MM-DD dengan maksimum 366 hari. Penjualan diakui pada konfirmasi pesanan. Pesanan lama tanpa waktu konfirmasi memakai waktu pembuatan. Laba kotor adalah penjualan produk setelah diskon dikurangi HPP. Laba bersih operasional menambahkan ongkir yang diterima lalu mengurangi biaya yang dicatat. Laporan menahan nilai laba ketika HPP pesanan belum lengkap. Superadmin dapat melengkapi HPP tersebut dan membatalkan catatan biaya melalui audit. Pengeluaran aktual harus dicatat agar laporan laba bersih mencakupnya.

Pelanggan mendaftar dengan nomor HP, mengelola profil dan buku alamat, lalu memilih alamat tersimpan saat checkout. Aktifkan gambar pembayaran dari **Pesanan → Pengaturan QR pembayaran** di dashboard superadmin. Checkout menyimpan versi gambar yang berlaku untuk pesanan tersebut. Customer yang menekan **Sudah bayar** masuk ke antrean pemeriksaan superadmin. Status terverifikasi hanya tercatat setelah tindakan admin. Gunakan gambar dari akun penerima resmi yang sudah diperiksa.

Loyalti didebit saat checkout dan dikembalikan saat pesanan dibatalkan. Setelah pembayaran diverifikasi, pelanggan mendapat 1 poin per Rp100 nilai produk yang dibayar setelah diskon dan potongan poin. Poin tidak diperoleh dari ongkir. Setiap poin yang ditukar mengurangi Rp1 nilai produk. Pembatalan mengoreksi poin yang telah dibukukan.
